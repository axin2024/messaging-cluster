package store

import (
	"context"
	"database/sql"
	"errors"
)

type SharedTaskPolicy struct {
	Queue            string `json:"queue"`
	AllowExcerpt     bool   `json:"allow_excerpt"`
	AllowAttachments bool   `json:"allow_attachments"`
}

type SharedTaskConnection struct {
	SharedTaskPolicy
	Channel      uint64 `json:"channel_id"`
	Version      uint64 `json:"version"`
	HostApproved bool   `json:"host_approved"`
	PeerApproved bool   `json:"peer_approved"`
	Revoked      bool   `json:"revoked"`
	Active       bool   `json:"active"`
	HostApp      uint64 `json:"host_app"`
	PeerApp      uint64 `json:"peer_app"`
}

type taskRelationship struct {
	link       uint64
	host, peer Scope
	active     bool
}

func (s *Store) TaskConnectionChannels(ctx context.Context, actor Scope, link, after uint64) ([]SharedChannel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.link_id,c.channel_key,c.title,c.audience,c.history_from
		FROM shared_channels c JOIN partner_links l ON l.id=c.link_id JOIN shared_spaces s ON s.id=l.space_id
		WHERE c.link_id=? AND c.id>? AND c.audience='shared'
		AND ((s.host_tenant=? AND s.host_app=?) OR (l.peer_tenant=? AND l.peer_app=?))
		ORDER BY c.id LIMIT 100`, link, after, actor.TenantID, actor.AppID, actor.TenantID, actor.AppID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SharedChannel, 0)
	for rows.Next() {
		var channel SharedChannel
		if err = rows.Scan(&channel.ID, &channel.LinkID, &channel.Key, &channel.Title, &channel.Audience, &channel.HistoryFrom); err != nil {
			return nil, err
		}
		out = append(out, channel)
	}
	return out, rows.Err()
}

func (s *Store) TaskDeliveryCounts(ctx context.Context, channel, version uint64) (map[string]uint64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status,COUNT(*) FROM shared_tasks WHERE channel_id=? AND connection_version=? GROUP BY status`, channel, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]uint64)
	for rows.Next() {
		var status string
		var count uint64
		if err = rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		out[status] = count
	}
	return out, rows.Err()
}

func taskLink(ctx context.Context, tx *sql.Tx, channel uint64, lock bool) (taskRelationship, error) {
	var value taskRelationship
	err := tx.QueryRowContext(ctx, "SELECT link_id FROM shared_channels WHERE id=? AND audience='shared'", channel).Scan(&value.link)
	if errors.Is(err, sql.ErrNoRows) {
		return value, ErrNotFound
	}
	if err != nil {
		return value, err
	}
	locking := ""
	if lock {
		locking = " FOR UPDATE OF l"
	}
	err = tx.QueryRowContext(ctx, `SELECT s.host_tenant,s.host_app,l.peer_tenant,l.peer_app,
		l.state='active' AND i.project_ends_at>UTC_TIMESTAMP(6) AND 'thread:write' MEMBER OF(l.accepted_scope)
		AND h.shared_enabled AND p.shared_enabled
		FROM partner_links l JOIN shared_spaces s ON s.id=l.space_id JOIN partner_invitations i ON i.id=l.invitation_id
		JOIN tenants h ON h.id=s.host_tenant JOIN tenants p ON p.id=l.peer_tenant WHERE l.id=?`+locking, value.link).
		Scan(&value.host.TenantID, &value.host.AppID, &value.peer.TenantID, &value.peer.AppID, &value.active)
	return value, err
}

func readTaskConnection(ctx context.Context, tx *sql.Tx, channel uint64, relationship taskRelationship) (SharedTaskConnection, error) {
	value := SharedTaskConnection{Channel: channel, HostApp: relationship.host.AppID, PeerApp: relationship.peer.AppID}
	err := tx.QueryRowContext(ctx, `SELECT version,queue_key,allow_excerpt,allow_attachments,host_approved,peer_approved,revoked_at IS NOT NULL
		FROM shared_task_connections WHERE channel_id=? ORDER BY version DESC LIMIT 1`, channel).
		Scan(&value.Version, &value.Queue, &value.AllowExcerpt, &value.AllowAttachments, &value.HostApproved, &value.PeerApproved, &value.Revoked)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	value.Active = relationship.active && value.HostApproved && value.PeerApproved && !value.Revoked
	return value, err
}

func (s *Store) SharedTaskConnection(ctx context.Context, actor Scope, channel, expected uint64, action string, policy SharedTaskPolicy) (SharedTaskConnection, error) {
	var out SharedTaskConnection
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	link, err := taskLink(ctx, tx, channel, action != "")
	if err != nil {
		return out, err
	}
	if actor != link.host && actor != link.peer {
		return out, ErrNotFound
	}
	out, err = readTaskConnection(ctx, tx, channel, link)
	if err != nil || action == "" {
		return out, err
	}
	if expected != out.Version || (!link.active && action != "revoke") {
		return out, ErrConflict
	}
	switch action {
	case "propose":
		if out.Version != 0 && !out.Revoked {
			return out, ErrConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO shared_task_connections
			(channel_id,version,queue_key,allow_excerpt,allow_attachments,host_approved,peer_approved) VALUES (?,?,?,?,?,?,?)`,
			channel, expected+1, policy.Queue, policy.AllowExcerpt, policy.AllowAttachments, actor == link.host, actor == link.peer)
	case "approve":
		if out.Version == 0 || out.Revoked {
			return out, ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE shared_task_connections SET host_approved=host_approved OR ?,peer_approved=peer_approved OR ?
			WHERE channel_id=? AND version=?`, actor == link.host, actor == link.peer, channel, expected)
	case "revoke":
		if out.Version == 0 {
			return out, ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `UPDATE shared_task_connections SET revoked_at=COALESCE(revoked_at,UTC_TIMESTAMP(6))
			WHERE channel_id=? AND version=?`, channel, expected)
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE shared_tasks SET status='cancelled',changed_at=UTC_TIMESTAMP(6),
				payload=JSON_REMOVE(payload,'$.excerpt','$.attachment_references')
				WHERE channel_id=? AND connection_version=? AND status IN ('queued','checking','failed')`, channel, expected)
		}
	default:
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	out, err = readTaskConnection(ctx, tx, channel, link)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}
