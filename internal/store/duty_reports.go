package store

import (
	"context"
	"time"
)

type HandoverIndex struct {
	ID       uint64 `json:"id"`
	From     uint64 `json:"from_user"`
	To       uint64 `json:"to_user"`
	State    string `json:"state"`
	Revision uint64 `json:"revision"`
}

func (s *Store) Handovers(ctx context.Context, session Session, channel, after uint64) ([]HandoverIndex, error) {
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, false)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,from_user,to_user,state,revision FROM duty_handovers WHERE channel_id=? AND id>? AND
		((from_app=? AND from_user=? AND from_grant=?) OR (to_app=? AND to_user=? AND to_grant=? AND state<>'draft'))
		ORDER BY id LIMIT 50`, channel, after, session.AppID, session.UserID, a.version, session.AppID, session.UserID, a.version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []HandoverIndex{}
	for rows.Next() {
		var h HandoverIndex
		if err = rows.Scan(&h.ID, &h.From, &h.To, &h.State, &h.Revision); err != nil {
			return nil, err
		}
		items = append(items, h)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

type BulletinTotal struct {
	BulletinID uint64    `json:"bulletin_id"`
	Version    uint64    `json:"version"`
	Deadline   time.Time `json:"deadline"`
	Seats      int       `json:"seats"`
	Confirmed  int       `json:"confirmed"`
	OnTime     int       `json:"on_time"`
	Overdue    int       `json:"overdue"`
	Revoked    int       `json:"revoked"`
}
type ReportSign struct {
	Handover uint64 `json:"handover_id"`
	DutySignature
}
type DutyReport struct {
	Channel    uint64          `json:"channel_id"`
	App        uint64          `json:"app_id"`
	Start      time.Time       `json:"starts_at"`
	End        time.Time       `json:"ends_at"`
	Bulletins  []BulletinTotal `json:"bulletins"`
	Signatures []ReportSign    `json:"signatures"`
}

func (s *Store) DutyReport(ctx context.Context, session Session, channel uint64, start, end time.Time) (DutyReport, error) {
	out := DutyReport{Channel: channel, App: session.AppID, Start: start.UTC(), End: end.UTC(), Bulletins: []BulletinTotal{}, Signatures: []ReportSign{}}
	if start.IsZero() || !start.Before(end) || end.Sub(start) > 31*24*time.Hour {
		return out, ErrConflict
	}
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, false)
	if err != nil {
		return out, err
	}
	if a.Audience != "shared" {
		return out, ErrNotFound
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.id,v.version,v.deadline,COUNT(*),COUNT(r.confirmed_at),SUM(IF(r.confirmed_at<=v.deadline,1,0)),
		SUM(IF(r.confirmed_at IS NULL AND v.deadline<UTC_TIMESTAMP(6) AND v.version=b.version AND b.withdrawn_at IS NULL AND g.revoked_at IS NULL AND g.expires_at>UTC_TIMESTAMP(6) AND g.grant_version=r.grant_version,1,0)),
		SUM(IF(g.id IS NULL OR g.grant_version<>r.grant_version OR g.revoked_at IS NOT NULL OR g.expires_at<=UTC_TIMESTAMP(6),1,0))
		FROM duty_bulletins b JOIN duty_bulletin_versions v ON v.bulletin_id=b.id JOIN shared_messages m ON m.channel_id=b.channel_id AND m.seq=v.source_seq
		JOIN duty_recipients r ON r.bulletin_id=b.id AND r.version=v.version AND r.app_id=?
		LEFT JOIN shared_grants g ON g.link_id=? AND g.app_id=r.app_id AND g.user_id=r.user_id
		WHERE b.channel_id=? AND v.created_at>=? AND v.created_at<? AND `+visibleSharedMessage("?")+` GROUP BY b.id,v.version,v.deadline ORDER BY b.id,v.version`,
		session.AppID, a.LinkID, channel, start.UTC(), end.UTC(), a.floor, a.floor)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var total BulletinTotal
		if err = rows.Scan(&total.BulletinID, &total.Version, &total.Deadline, &total.Seats, &total.Confirmed, &total.OnTime, &total.Overdue, &total.Revoked); err != nil {
			return out, err
		}
		out.Bulletins = append(out.Bulletins, total)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if err = rows.Close(); err != nil {
		return out, err
	}
	signs, err := tx.QueryContext(ctx, `SELECT h.id,s.revision,s.action,s.user_id,s.device_id,s.signed_at,s.snapshot_hash
		FROM duty_handovers h JOIN duty_handover_signatures s ON s.handover_id=h.id WHERE h.channel_id=? AND s.signed_at>=? AND s.signed_at<?
		AND ((h.from_app=? AND h.from_user=? AND h.from_grant=?) OR (h.to_app=? AND h.to_user=? AND h.to_grant=?)) ORDER BY s.signed_at,h.id,s.revision`,
		channel, start.UTC(), end.UTC(), session.AppID, session.UserID, a.version, session.AppID, session.UserID, a.version)
	if err != nil {
		return out, err
	}
	defer signs.Close()
	for signs.Next() {
		var row ReportSign
		if err = signs.Scan(&row.Handover, &row.Revision, &row.Action, &row.User, &row.Device, &row.At, &row.Hash); err != nil {
			return out, err
		}
		out.Signatures = append(out.Signatures, row)
	}
	if err = signs.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit()
}
