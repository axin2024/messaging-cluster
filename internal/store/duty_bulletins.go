package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

type BulletinInput struct {
	RequestKey string    `json:"request_key"`
	Previous   uint64    `json:"previous_version"`
	Body       string    `json:"body"`
	Deadline   time.Time `json:"deadline"`
	Recipients []uint64  `json:"audience"`
}

type Bulletin struct {
	ID      uint64 `json:"id"`
	Version uint64 `json:"version"`
	Source  uint64 `json:"source_seq"`
}

func (s *Store) PublishBulletin(ctx context.Context, session Session, channel, id uint64, input BulletinInput) (Bulletin, error) {
	var out Bulletin
	input.Deadline = input.Deadline.UTC().Truncate(time.Microsecond)
	input.Recipients = slices.Clone(input.Recipients)
	slices.Sort(input.Recipients)
	encoded, err := json.Marshal(input)
	if err != nil {
		return out, err
	}
	hash := sha256.Sum256(encoded)
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	access, err := lockSharedAccess(ctx, tx, session, channel, true)
	if err != nil {
		return out, err
	}
	if access.Audience != "shared" {
		return out, ErrNotFound
	}
	var withdrawn sql.NullTime
	var existing, author, current uint64
	if id == 0 {
		if input.Previous != 0 {
			return out, ErrConflict
		}
		err = tx.QueryRowContext(ctx, "SELECT id,publisher,version,withdrawn_at FROM duty_bulletins WHERE channel_id=? AND publisher=? AND request_key=?", channel, session.UserID, input.RequestKey).Scan(&existing, &author, &current, &withdrawn)
	} else {
		err = tx.QueryRowContext(ctx, "SELECT id,publisher,version,withdrawn_at FROM duty_bulletins WHERE id=? AND channel_id=?", id, channel).Scan(&existing, &author, &current, &withdrawn)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if id != 0 && existing == 0 {
		return out, ErrNotFound
	}
	version := input.Previous + 1
	if existing != 0 {
		if author != session.UserID {
			return out, ErrForbidden
		}
		if withdrawn.Valid {
			return out, ErrConflict
		}
		if current >= version {
			var previous []byte
			err = tx.QueryRowContext(ctx, "SELECT source_seq,request_hash FROM duty_bulletin_versions WHERE bulletin_id=? AND version=?", existing, version).Scan(&out.Source, &previous)
			if err != nil {
				return out, err
			}
			if !bytes.Equal(hash[:], previous) {
				return out, ErrPayloadConflict
			}
			out.ID, out.Version = existing, version
			return out, tx.Commit()
		}
		if current != input.Previous {
			return out, ErrConflict
		}
	}
	var future bool
	if err = tx.QueryRowContext(ctx, "SELECT ?>UTC_TIMESTAMP(6)", input.Deadline).Scan(&future); err != nil {
		return out, err
	}
	if !future {
		return out, ErrConflict
	}
	seats, err := dutySeats(ctx, tx, channel)
	if err != nil {
		return out, err
	}
	users := make([]uint64, 0, len(seats))
	for _, seat := range seats {
		users = append(users, seat.UserID)
	}
	slices.Sort(users)
	if len(users) == 0 || !slices.Equal(users, input.Recipients) {
		return out, ErrConflict
	}
	if existing == 0 {
		res, err := tx.ExecContext(ctx, "INSERT INTO duty_bulletins(channel_id,publisher,request_key,version) VALUES(?,?,?,?)", channel, session.UserID, input.RequestKey, version)
		if err != nil {
			return out, err
		}
		n, err := res.LastInsertId()
		if err != nil {
			return out, err
		}
		existing = uint64(n)
	} else if _, err = tx.ExecContext(ctx, "UPDATE duty_bulletins SET version=? WHERE id=?", version, existing); err != nil {
		return out, err
	}
	// The native channel message enforces the same attachment, history and retention rules as the workbench.
	message := SharedMessageInput{ClientID: fmt.Sprintf("duty/%d/%d", existing, version), Body: input.Body}
	out.Source, err = appendSharedMessage(ctx, tx, session, access, message, nil)
	if err != nil {
		return out, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO duty_bulletin_versions(bulletin_id,version,channel_id,source_seq,deadline,request_hash) VALUES(?,?,?,?,?,?)",
		existing, version, channel, out.Source, input.Deadline, hash[:]); err != nil {
		return out, err
	}
	for _, seat := range seats {
		if _, err = tx.ExecContext(ctx, "INSERT INTO duty_recipients(bulletin_id,version,app_id,user_id,grant_version) VALUES(?,?,?,?,?)",
			existing, version, seat.AppID, seat.UserID, seat.GrantVersion); err != nil {
			return out, err
		}
	}
	out.ID, out.Version = existing, version
	return out, tx.Commit()
}

type BulletinEntry struct {
	Bulletin
	Current   uint64    `json:"current_version"`
	Body      string    `json:"body"`
	Deadline  time.Time `json:"deadline"`
	Withdrawn bool      `json:"withdrawn"`
	Publisher uint64    `json:"publisher"`
	Recipient bool      `json:"recipient"`
	Confirmed bool      `json:"confirmed"`
	Escalated bool      `json:"escalated"`
}

func (s *Store) BulletinFeed(ctx context.Context, session Session, channel, after uint64) ([]BulletinEntry, error) {
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, false)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.id,v.version,v.source_seq,b.version,m.body,v.deadline,b.withdrawn_at IS NOT NULL,b.publisher,
		r.user_id IS NOT NULL,r.confirmed_at IS NOT NULL,e.user_id IS NOT NULL FROM duty_bulletins b
		JOIN duty_bulletin_versions v ON v.bulletin_id=b.id AND v.version=b.version
		JOIN shared_messages m ON m.channel_id=b.channel_id AND m.seq=v.source_seq
		LEFT JOIN duty_recipients r ON r.bulletin_id=b.id AND r.version=v.version AND r.app_id=? AND r.user_id=? AND r.grant_version=?
		LEFT JOIN duty_escalations e ON e.bulletin_id=r.bulletin_id AND e.version=r.version AND e.app_id=r.app_id AND e.user_id=r.user_id
		WHERE b.channel_id=? AND b.id>? AND (r.user_id IS NOT NULL OR b.publisher=?) AND `+visibleSharedMessage("?")+` ORDER BY b.id LIMIT 50`,
		session.AppID, session.UserID, a.version, channel, after, session.UserID, a.floor, a.floor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []BulletinEntry{}
	for rows.Next() {
		var b BulletinEntry
		if err = rows.Scan(&b.ID, &b.Version, &b.Source, &b.Current, &b.Body, &b.Deadline, &b.Withdrawn, &b.Publisher, &b.Recipient, &b.Confirmed, &b.Escalated); err != nil {
			return nil, err
		}
		items = append(items, b)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

func (s *Store) BulletinAction(ctx context.Context, session Session, channel, id, version uint64, action string) error {
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, action == "withdraw")
	if err != nil {
		return err
	}
	var current, author, source uint64
	var withdrawn bool
	err = tx.QueryRowContext(ctx, `SELECT b.version,b.publisher,b.withdrawn_at IS NOT NULL,v.source_seq FROM duty_bulletins b JOIN duty_bulletin_versions v ON v.bulletin_id=b.id
		WHERE b.channel_id=? AND b.id=? AND v.version=? FOR UPDATE`, channel, id, version).Scan(&current, &author, &withdrawn, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err = checkSharedReference(ctx, tx, a, source, false); err != nil {
		return err
	}
	if version != current {
		return ErrConflict
	}
	if action == "withdraw" {
		if author != session.UserID {
			return ErrForbidden
		}
		if _, err = tx.ExecContext(ctx, "UPDATE duty_bulletins SET withdrawn_at=COALESCE(withdrawn_at,UTC_TIMESTAMP(6)) WHERE id=?", id); err != nil {
			return err
		}
		return tx.Commit()
	}
	if withdrawn {
		return ErrConflict
	}
	args := []any{id, version, session.AppID, session.UserID}
	var gv uint64
	err = tx.QueryRowContext(ctx, "SELECT grant_version FROM duty_recipients WHERE bulletin_id=? AND version=? AND app_id=? AND user_id=? FOR UPDATE", args...).Scan(&gv)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if gv != a.version {
		return ErrForbidden
	}
	switch action {
	case "delivered":
		_, err = tx.ExecContext(ctx, `INSERT INTO duty_deliveries(bulletin_id,version,app_id,user_id,device_id) VALUES(?,?,?,?,?) ON DUPLICATE KEY UPDATE delivered_at=delivered_at`, append(args, session.DeviceID)...)
	case "open", "confirm":
		column := "opened_at"
		if action == "confirm" {
			column = "confirmed_at"
		}
		_, err = tx.ExecContext(ctx, "UPDATE duty_recipients SET "+column+"=COALESCE("+column+",UTC_TIMESTAMP(6)) WHERE bulletin_id=? AND version=? AND app_id=? AND user_id=?", args...)
	default:
		return ErrConflict
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
