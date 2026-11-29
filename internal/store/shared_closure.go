package store

import (
	"context"
	"database/sql"
)

const closureChannels = " FROM shared_channels WHERE link_id=? AND (? OR audience='shared')"

type ClosureChannel struct {
	ID       uint64 `json:"channel_id"`
	Title    string `json:"title"`
	Audience string `json:"audience"`
}

type PartnerClosurePreview struct {
	Channels         []ClosureChannel `json:"channels"`
	Epoch            uint64           `json:"grant_epoch"`
	ChannelRevision  uint64           `json:"channel_revision"`
	NextAfter        uint64           `json:"next_after,omitempty"`
	OnlineRead       bool             `json:"online_read"`
	ArchiveAvailable bool             `json:"archive_available"`
}

func closureChannelRevision(ctx context.Context, tx *sql.Tx, link uint64, host bool) (uint64, error) {
	var revision uint64
	err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(id),0)"+closureChannels, link, host).Scan(&revision)
	return revision, err
}

func (s *Store) PreviewPartnerClosure(ctx context.Context, actor Scope, link, after uint64) (PartnerClosurePreview, error) {
	var preview PartnerClosurePreview
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return preview, err
	}
	defer tx.Rollback()
	access, err := lockSharedAdminLink(ctx, tx, actor, link, false)
	if err != nil {
		return preview, err
	}
	if access.state == "closed" {
		return preview, ErrConflict
	}
	preview.Epoch = access.epoch
	preview.OnlineRead = access.live
	preview.ArchiveAvailable = access.live && access.state == "active"
	host := actor == access.host
	preview.ChannelRevision, err = closureChannelRevision(ctx, tx, link, host)
	if err != nil {
		return preview, err
	}
	const pageSize = 100
	rows, err := tx.QueryContext(ctx, "SELECT id,title,audience"+closureChannels+" AND id>? ORDER BY id LIMIT ?",
		link, host, after, pageSize+1)
	if err != nil {
		return preview, err
	}
	defer rows.Close()
	preview.Channels = make([]ClosureChannel, 0)
	for rows.Next() {
		if len(preview.Channels) == pageSize {
			preview.NextAfter = preview.Channels[pageSize-1].ID
			break
		}
		var channel ClosureChannel
		if err := rows.Scan(&channel.ID, &channel.Title, &channel.Audience); err != nil {
			return preview, err
		}
		preview.Channels = append(preview.Channels, channel)
	}
	if err := rows.Err(); err != nil {
		return preview, err
	}
	if err := rows.Close(); err != nil {
		return preview, err
	}
	return preview, tx.Commit()
}
