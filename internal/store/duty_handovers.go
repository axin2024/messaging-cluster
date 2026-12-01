package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

type HandoverSelection struct {
	Tasks     []uint64 `json:"task_ids"`
	Bulletins []uint64 `json:"bulletin_ids"`
}
type HandoverInput struct {
	RequestKey string `json:"request_key"`
	Next       uint64 `json:"to_user"`
	HandoverSelection
}
type HandoverItem struct {
	Kind      string    `json:"kind"`
	ID        uint64    `json:"id"`
	Source    uint64    `json:"source_seq"`
	Root      uint64    `json:"root_seq"`
	Status    string    `json:"status"`
	Version   uint64    `json:"version"`
	ChangedAt time.Time `json:"changed_at"`
}
type DutySignature struct {
	Revision uint64    `json:"revision"`
	Action   string    `json:"action"`
	User     uint64    `json:"user_id"`
	Device   uint64    `json:"device_id"`
	At       time.Time `json:"signed_at"`
	Hash     string    `json:"snapshot_sha256"`
}
type Handover struct {
	ID                                 uint64          `json:"id"`
	From                               uint64          `json:"from_user"`
	To                                 uint64          `json:"to_user"`
	Revision                           uint64          `json:"revision"`
	State                              string          `json:"state"`
	Items                              []HandoverItem  `json:"items"`
	Signatures                         []DutySignature `json:"signatures"`
	fromApp, toApp, fromGrant, toGrant uint64
	selection                          HandoverSelection
}

func channelUser(ctx context.Context, tx *sql.Tx, channel, user uint64) (app, grant, floor uint64, err error) {
	err = tx.QueryRowContext(ctx, "SELECT g.app_id,g.grant_version,"+sharedHistoryFloor+mentionAudience+" AND g.user_id=?", channel, 0, 0, user).Scan(&app, &grant, &floor)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

func handoverFacts(ctx context.Context, tx *sql.Tx, a sharedAccess, selected HandoverSelection, receiver uint64, initial bool) ([]HandoverItem, error) {
	items := make([]HandoverItem, 0, len(selected.Tasks)+len(selected.Bulletins))
	for _, id := range selected.Tasks {
		var item HandoverItem
		item.Kind = "task"
		err := tx.QueryRowContext(ctx, `SELECT id,source_seq,root_seq,status,external_version,changed_at FROM shared_tasks WHERE channel_id=? AND id=? FOR SHARE`,
			a.ID, id).Scan(&item.ID, &item.Source, &item.Root, &item.Status, &item.Version, &item.ChangedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if initial && (item.Status == "closed" || item.Status == "cancelled") {
			return nil, ErrConflict
		}
		items = append(items, item)
	}
	for _, id := range selected.Bulletins {
		var item HandoverItem
		item.Kind = "bulletin"
		err := tx.QueryRowContext(ctx, `SELECT b.id,v.source_seq,v.source_seq,v.version,CASE WHEN b.withdrawn_at IS NOT NULL THEN 'withdrawn'
			WHEN r.confirmed_at IS NOT NULL THEN 'confirmed' ELSE 'pending' END,COALESCE(b.withdrawn_at,r.confirmed_at,v.created_at)
			FROM duty_bulletins b JOIN duty_bulletin_versions v ON v.bulletin_id=b.id AND v.version=b.version
			JOIN duty_recipients r ON r.bulletin_id=b.id AND r.version=b.version AND r.user_id=?
			WHERE b.channel_id=? AND b.id=? FOR SHARE`, receiver, a.ID, id).Scan(&item.ID, &item.Source, &item.Root, &item.Version, &item.Status, &item.ChangedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if initial && item.Status != "pending" {
			return nil, ErrConflict
		}
		items = append(items, item)
	}
	for _, item := range items {
		if err := checkSharedReference(ctx, tx, a, item.Source, false); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func loadHandover(ctx context.Context, tx *sql.Tx, a sharedAccess, session Session, id uint64) (Handover, error) {
	var out Handover
	var raw, selected []byte
	err := tx.QueryRowContext(ctx, `SELECT id,from_user,to_user,from_app,to_app,from_grant,to_grant,revision,state,selection,snapshot FROM duty_handovers
		WHERE id=? AND channel_id=? AND ((from_user=? AND from_app=? AND from_grant=?) OR (to_user=? AND to_app=? AND to_grant=?))`,
		id, a.ID, session.UserID, session.AppID, a.version, session.UserID, session.AppID, a.version).
		Scan(&out.ID, &out.From, &out.To, &out.fromApp, &out.toApp, &out.fromGrant, &out.toGrant, &out.Revision, &out.State, &selected, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	if out.State == "draft" && out.To == session.UserID {
		return out, ErrNotFound
	}
	if err = json.Unmarshal(raw, &out.Items); err != nil {
		return out, err
	}
	if err = json.Unmarshal(selected, &out.selection); err != nil {
		return out, err
	}
	for _, item := range out.Items {
		if err = checkSharedReference(ctx, tx, a, item.Source, false); err != nil {
			return out, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT revision,action,user_id,device_id,signed_at,snapshot_hash FROM duty_handover_signatures WHERE handover_id=? ORDER BY revision,signed_at,action", id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	out.Signatures = []DutySignature{}
	for rows.Next() {
		var sig DutySignature
		if err = rows.Scan(&sig.Revision, &sig.Action, &sig.User, &sig.Device, &sig.At, &sig.Hash); err != nil {
			return out, err
		}
		out.Signatures = append(out.Signatures, sig)
	}
	return out, rows.Err()
}

func (s *Store) CreateHandover(ctx context.Context, session Session, channel uint64, in HandoverInput) (Handover, error) {
	var out Handover
	if in.Next == 0 || in.Next == session.UserID || len(in.Tasks)+len(in.Bulletins) == 0 || len(in.Tasks)+len(in.Bulletins) > 60 {
		return out, ErrConflict
	}
	for _, list := range [][]uint64{in.Tasks, in.Bulletins} {
		slices.Sort(list)
		if len(list) > 0 && (list[0] == 0 || len(slices.Compact(slices.Clone(list))) != len(list)) {
			return out, ErrConflict
		}
	}
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, true)
	if err != nil {
		return out, err
	}
	if a.Audience != "shared" {
		return out, ErrNotFound
	}
	var id uint64
	err = tx.QueryRowContext(ctx, "SELECT id FROM duty_handovers WHERE channel_id=? AND from_user=? AND request_key=?", channel, session.UserID, in.RequestKey).Scan(&id)
	if err == nil {
		out, err = loadHandover(ctx, tx, a, session, id)
		if err != nil {
			return out, err
		}
		if out.To != in.Next || !slices.Equal(out.selection.Tasks, in.Tasks) || !slices.Equal(out.selection.Bulletins, in.Bulletins) {
			return out, ErrPayloadConflict
		}
		return out, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	seats, err := dutySeats(ctx, tx, channel)
	if err != nil {
		return out, err
	}
	if !slices.ContainsFunc(seats, func(seat DutySeat) bool { return seat.UserID == session.UserID }) {
		return out, ErrForbidden
	}
	app, grant, floor, err := channelUser(ctx, tx, channel, in.Next)
	if err != nil {
		return out, err
	}
	var assigned bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_duty_shifts sh LEFT JOIN shared_duty_delegations d ON d.shift_id=sh.id AND d.ends_at>UTC_TIMESTAMP(6)
		WHERE sh.channel_id=? AND sh.app_id=? AND sh.ends_at>UTC_TIMESTAMP(6) AND ((sh.user_id=? AND sh.grant_version=?) OR (d.user_id=? AND d.grant_version=?)))`, channel, app, in.Next, grant, in.Next, grant).Scan(&assigned)
	if err != nil {
		return out, err
	}
	if !assigned {
		return out, ErrForbidden
	}
	a.floor = max(a.floor, floor)
	items, err := handoverFacts(ctx, tx, a, in.HandoverSelection, in.Next, true)
	if err != nil {
		return out, err
	}
	selection, err := json.Marshal(in.HandoverSelection)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return out, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO duty_handovers(channel_id,from_user,from_app,from_grant,to_user,to_app,to_grant,request_key,selection,snapshot)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, channel, session.UserID, session.AppID, a.version, in.Next, app, grant, in.RequestKey, selection, raw)
	if err != nil {
		return out, err
	}
	inserted, err := res.LastInsertId()
	if err != nil {
		return out, err
	}
	out, err = loadHandover(ctx, tx, a, session, uint64(inserted))
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func (s *Store) HandoverAction(ctx context.Context, session Session, channel, id, revision uint64, action string) (Handover, error) {
	var out Handover
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, action != "read")
	if err != nil {
		return out, err
	}
	out, err = loadHandover(ctx, tx, a, session, id)
	if err != nil {
		return out, err
	}
	if action == "read" {
		return out, tx.Commit()
	}
	if revision != out.Revision {
		return out, ErrConflict
	}
	if (action == "send" || action == "refresh") && session.UserID != out.From || action == "accept" && session.UserID != out.To {
		return out, ErrForbidden
	}
	if action == "accept" && out.State == "accepted" || action == "send" && out.State != "draft" {
		return out, tx.Commit()
	}
	if out.State == "accepted" || action == "accept" && out.State != "sent" {
		return out, ErrConflict
	}
	_, vg1, f1, err := channelUser(ctx, tx, channel, out.From)
	if err != nil {
		return out, err
	}
	_, vg2, f2, err := channelUser(ctx, tx, channel, out.To)
	if err != nil {
		return out, err
	}
	if vg1 != out.fromGrant || vg2 != out.toGrant {
		return out, ErrForbidden
	}
	a.floor = max(f1, f2)
	facts, err := handoverFacts(ctx, tx, a, out.selection, out.To, false)
	if err != nil {
		return out, err
	}
	now, err := json.Marshal(facts)
	if err != nil {
		return out, err
	}
	previous, err := json.Marshal(out.Items)
	if err != nil {
		return out, err
	}
	switch action {
	case "refresh":
		if string(now) != string(previous) {
			_, err = tx.ExecContext(ctx, "UPDATE duty_handovers SET revision=revision+1,state='draft',snapshot=? WHERE id=?", now, id)
		}
	case "send", "accept":
		if string(now) != string(previous) {
			return out, ErrConflict
		}
		state := "sent"
		if action == "accept" {
			state = "accepted"
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO duty_handover_signatures(handover_id,revision,action,user_id,device_id,snapshot_hash) VALUES(?,?,?,?,?,?)",
			id, revision, state, session.UserID, session.DeviceID, fmt.Sprintf("%x", sha256.Sum256(now)))
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE duty_handovers SET state=? WHERE id=?", state, id)
		}
	default:
		return out, ErrConflict
	}
	if err != nil {
		return out, err
	}
	out, err = loadHandover(ctx, tx, a, session, id)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}
