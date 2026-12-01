package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type DutyReceipt struct {
	App       uint64     `json:"app_id"`
	User      uint64     `json:"user_id"`
	Devices   uint64     `json:"delivered_devices"`
	Opened    *time.Time `json:"opened_at"`
	Confirmed *time.Time `json:"confirmed_at"`
	Escalated *time.Time `json:"reminded_at"`
	Revoked   bool       `json:"revoked"`
}

type DutyReceiptReport struct {
	Bulletin
	Deadline   time.Time     `json:"deadline"`
	Withdrawn  bool          `json:"withdrawn"`
	Recipients []DutyReceipt `json:"recipients"`
	OnTime     int           `json:"on_time"`
	Confirmed  int           `json:"confirmed"`
}

func (s *Store) BulletinReceipts(ctx context.Context, session Session, channel, id, version uint64) (DutyReceiptReport, error) {
	out := DutyReceiptReport{Recipients: []DutyReceipt{}}
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, false)
	if err != nil {
		return out, err
	}
	err = tx.QueryRowContext(ctx, `SELECT v.bulletin_id,v.version,v.source_seq,v.deadline,b.withdrawn_at IS NOT NULL
		FROM duty_bulletin_versions v JOIN duty_bulletins b ON b.id=v.bulletin_id WHERE v.channel_id=? AND v.bulletin_id=? AND v.version=?
		AND (b.publisher=? OR EXISTS (SELECT 1 FROM duty_recipients r WHERE r.bulletin_id=v.bulletin_id AND r.version=v.version
		AND r.app_id=? AND r.user_id=? AND r.grant_version=?))`,
		channel, id, version, session.UserID, session.AppID, session.UserID, a.version).Scan(&out.ID, &out.Version, &out.Source, &out.Deadline, &out.Withdrawn)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	if err = checkSharedReference(ctx, tx, a, out.Source, false); err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.app_id,r.user_id,
		(SELECT COUNT(*) FROM duty_deliveries d WHERE d.bulletin_id=r.bulletin_id AND d.version=r.version AND d.app_id=r.app_id AND d.user_id=r.user_id),
		r.opened_at,r.confirmed_at,e.escalated_at,(g.id IS NULL OR g.grant_version<>r.grant_version OR g.revoked_at IS NOT NULL OR g.expires_at<=UTC_TIMESTAMP(6))
		FROM duty_recipients r LEFT JOIN shared_grants g ON g.link_id=? AND g.app_id=r.app_id AND g.user_id=r.user_id
		LEFT JOIN duty_escalations e ON e.bulletin_id=r.bulletin_id AND e.version=r.version AND e.app_id=r.app_id AND e.user_id=r.user_id
		WHERE r.bulletin_id=? AND r.version=? ORDER BY r.app_id,r.user_id`, a.LinkID, id, version)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var receipt DutyReceipt
		if err = rows.Scan(&receipt.App, &receipt.User, &receipt.Devices, &receipt.Opened, &receipt.Confirmed, &receipt.Escalated, &receipt.Revoked); err != nil {
			return out, err
		}
		if receipt.Confirmed != nil {
			out.Confirmed++
			if !receipt.Confirmed.After(out.Deadline) {
				out.OnTime++
			}
		}
		out.Recipients = append(out.Recipients, receipt)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// Each pending row becomes an inbox reminder. The unique account/version key survives retries.
const overdueRecipients = ` FROM duty_recipients r JOIN duty_bulletins b ON b.id=r.bulletin_id AND b.version=r.version
	JOIN duty_bulletin_versions v ON v.bulletin_id=r.bulletin_id AND v.version=r.version
	JOIN shared_channels c ON c.id=b.channel_id JOIN partner_links l ON l.id=c.link_id JOIN shared_spaces s ON s.id=l.space_id
	JOIN partner_invitations i ON i.id=l.invitation_id JOIN tenants th ON th.id=s.host_tenant JOIN tenants tp ON tp.id=l.peer_tenant
	JOIN shared_grants g ON g.link_id=l.id AND g.app_id=r.app_id AND g.user_id=r.user_id AND g.grant_version=r.grant_version
	JOIN shared_messages m ON m.channel_id=c.id AND m.seq=v.source_seq
	LEFT JOIN duty_escalations e ON e.bulletin_id=r.bulletin_id AND e.version=r.version AND e.app_id=r.app_id AND e.user_id=r.user_id
	WHERE e.user_id IS NULL AND b.withdrawn_at IS NULL AND r.confirmed_at IS NULL AND v.deadline<UTC_TIMESTAMP(6)
	AND th.shared_enabled AND tp.shared_enabled AND l.state='active' AND i.project_ends_at>UTC_TIMESTAMP(6)
	AND g.revoked_at IS NULL AND g.expires_at>UTC_TIMESTAMP(6) AND (g.app_id=s.host_app OR 'project:read' MEMBER OF(l.accepted_scope))
	AND ` + sharedHistoryFloor + `<=m.project_seq AND m.hidden_at IS NULL AND (m.retained_until IS NULL OR m.retained_until>UTC_TIMESTAMP(6)) `

func (s *Store) RemindOverdueDuty(ctx context.Context) (int64, error) {
	var link uint64
	err := s.db.QueryRowContext(ctx, "SELECT l.id"+overdueRecipients+"ORDER BY v.deadline,b.id LIMIT 1").Scan(&link)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, "SELECT id FROM partner_links WHERE id=? FOR UPDATE", link).Scan(&link); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO duty_escalations(bulletin_id,version,app_id,user_id) SELECT r.bulletin_id,r.version,r.app_id,r.user_id`+
		overdueRecipients+"AND l.id=? ORDER BY v.deadline,r.bulletin_id,r.user_id LIMIT 100", link)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}
