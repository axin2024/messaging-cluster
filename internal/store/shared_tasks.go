package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

type SharedTaskInput struct {
	RequestKey  string   `json:"request_key"`
	Version     uint64   `json:"connection_version"`
	Title       string   `json:"title"`
	AssigneeApp uint64   `json:"assignee_app"`
	DueDate     string   `json:"due_date,omitempty"`
	Excerpt     bool     `json:"include_excerpt"`
	Attachments []uint64 `json:"attachments,omitempty"`
}

type ServiceTaskPayload struct {
	Title       string   `json:"title"`
	AssigneeApp uint64   `json:"assignee_app"`
	DueDate     string   `json:"due_date,omitempty"`
	Excerpt     string   `json:"excerpt,omitempty"`
	Attachments []uint64 `json:"attachment_references,omitempty"`
}

type SharedTask struct {
	ID          uint64    `json:"id"`
	Channel     uint64    `json:"channel_id"`
	Source      uint64    `json:"source_seq"`
	Root        uint64    `json:"root_seq"`
	Version     uint64    `json:"connection_version"`
	Title       string    `json:"title"`
	AssigneeApp uint64    `json:"assignee_app"`
	DueDate     string    `json:"due_date,omitempty"`
	ExternalID  *string   `json:"external_id,omitempty"`
	Status      string    `json:"status"`
	ChangedAt   time.Time `json:"changed_at"`
}

type SharedTaskSource struct {
	Connection  SharedTaskConnection `json:"connection"`
	Root        uint64               `json:"root_seq"`
	Attachments []Attachment         `json:"attachments"`
}

const sharedTaskColumns = `t.id,t.channel_id,t.source_seq,t.root_seq,t.connection_version,
	t.payload->>'$.title',t.assignee_app,COALESCE(t.payload->>'$.due_date',''),t.external_id,t.status,t.changed_at`

func scanSharedTask(row interface{ Scan(...any) error }) (SharedTask, error) {
	var out SharedTask
	err := row.Scan(&out.ID, &out.Channel, &out.Source, &out.Root, &out.Version, &out.Title, &out.AssigneeApp,
		&out.DueDate, &out.ExternalID, &out.Status, &out.ChangedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return out, err
}

func readTaskSource(ctx context.Context, tx *sql.Tx, access sharedAccess, seq uint64) (uint64, string, error) {
	var root uint64
	var body string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(m.root_seq,m.seq),m.body FROM shared_messages m
		WHERE m.channel_id=? AND m.seq=? AND `+visibleSharedMessage("?"), access.ID, seq, access.floor, access.floor).
		Scan(&root, &body)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return root, body, err
}

func (s *Store) PreviewSharedTask(ctx context.Context, session Session, channel, seq uint64) (SharedTaskSource, error) {
	var out SharedTaskSource
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, true)
	if err != nil {
		return out, err
	}
	link, err := taskLink(ctx, tx, channel, false)
	if err != nil {
		return out, err
	}
	out.Connection, err = readTaskConnection(ctx, tx, channel, link)
	if err != nil {
		return out, err
	}
	out.Root, _, err = readTaskSource(ctx, tx, a, seq)
	if err != nil {
		return out, err
	}
	if out.Connection.Active && out.Connection.AllowAttachments {
		messages := []SharedMessage{{Seq: seq}}
		if err = loadSharedFiles(ctx, tx, channel, messages); err != nil {
			return out, err
		}
		out.Attachments = messages[0].Attachments
	}
	return out, tx.Commit()
}

func (s *Store) CreateSharedTask(ctx context.Context, session Session, channel, seq uint64, input SharedTaskInput) (SharedTask, error) {
	var out SharedTask
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, true)
	if err != nil {
		return out, err
	}
	link, err := taskLink(ctx, tx, channel, false)
	if err != nil {
		return out, err
	}
	connection, err := readTaskConnection(ctx, tx, channel, link)
	if err != nil {
		return out, err
	}
	root, body, err := readTaskSource(ctx, tx, a, seq)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return out, err
	}
	hash := sha256.Sum256(raw)
	var existingID, originalSeq uint64
	var originalHash []byte
	err = tx.QueryRowContext(ctx, `SELECT id,source_seq,request_hash FROM shared_tasks WHERE channel_id=? AND origin_user=? AND request_key=?`,
		channel, session.UserID, input.RequestKey).Scan(&existingID, &originalSeq, &originalHash)
	if err == nil {
		if originalSeq != seq || !bytes.Equal(originalHash, hash[:]) {
			return out, ErrPayloadConflict
		}
		out, err = scanSharedTask(tx.QueryRowContext(ctx, "SELECT "+sharedTaskColumns+" FROM shared_tasks t WHERE id=?", existingID))
		if err != nil {
			return out, err
		}
		return out, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if !connection.Active || connection.Version != input.Version {
		return out, ErrConflict
	}
	if (input.AssigneeApp != connection.HostApp && input.AssigneeApp != connection.PeerApp) ||
		(input.Excerpt && !connection.AllowExcerpt) || (len(input.Attachments) > 0 && !connection.AllowAttachments) {
		return out, ErrForbidden
	}
	for _, file := range input.Attachments {
		if _, _, err = sharedFile(ctx, tx, a, seq, file); err != nil {
			return out, err
		}
	}
	payload := ServiceTaskPayload{Title: input.Title, AssigneeApp: input.AssigneeApp, DueDate: input.DueDate, Attachments: input.Attachments}
	if input.Excerpt {
		runes := []rune(body)
		payload.Excerpt = string(runes[:min(400, len(runes))])
	}
	bodyJSON, err := json.Marshal(payload)
	if err != nil {
		return out, err
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return out, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO shared_tasks
		(channel_id,connection_version,source_seq,root_seq,origin_tenant,origin_app,origin_user,origin_device,credential_version,
		grant_version,assignee_app,request_key,request_hash,operation,payload) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		channel, connection.Version, seq, root, session.TenantID, session.AppID, session.UserID, session.DeviceID,
		session.CredentialVersion, a.version, input.AssigneeApp, input.RequestKey, hash[:], hex.EncodeToString(random[:]), bodyJSON)
	if err != nil {
		return out, conflict(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return out, err
	}
	out, err = scanSharedTask(tx.QueryRowContext(ctx, "SELECT "+sharedTaskColumns+" FROM shared_tasks t WHERE id=?", id))
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func sharedThreadTasks(ctx context.Context, tx *sql.Tx, a sharedAccess, root uint64) ([]SharedTask, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+sharedTaskColumns+` FROM shared_tasks t
		JOIN shared_messages m ON m.channel_id=t.channel_id AND m.seq=t.source_seq
		WHERE t.channel_id=? AND t.root_seq=? AND `+visibleSharedMessage("?")+` ORDER BY t.id DESC LIMIT 100`, a.ID, root, a.floor, a.floor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SharedTask, 0)
	for rows.Next() {
		task, err := scanSharedTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, rows.Err()
}
