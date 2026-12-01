package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
	_ "time/tzdata"
)

type DutyShiftInput struct {
	Desk   string    `json:"desk"`
	UserID uint64    `json:"user_id"`
	Zone   string    `json:"time_zone"`
	Starts time.Time `json:"starts_at"`
	Ends   time.Time `json:"ends_at"`
}

type DutyShift struct {
	ID uint64 `json:"id"`
	DutyShiftInput
	Delegations []DutyDelegate `json:"delegations"`
}

type DutyDelegate struct {
	ID     uint64    `json:"id"`
	UserID uint64    `json:"user_id"`
	Starts time.Time `json:"starts_at"`
	Ends   time.Time `json:"ends_at"`
}

type DutySeat struct {
	Scope
	UserID       uint64 `json:"user_id"`
	DisplayName  string `json:"display_name"`
	GrantVersion uint64 `json:"-"`
}

// Joining the original membership version prevents a revoke/regrant from reviving a shift.
func dutySeats(ctx context.Context, tx *sql.Tx, channel uint64) ([]DutySeat, error) {
	rows, err := tx.QueryContext(ctx, `WITH officers AS (
		SELECT sh.tenant_id,sh.app_id,COALESCE(d.user_id,sh.user_id) AS user_id,COALESCE(d.grant_version,sh.grant_version) AS grant_version
		FROM shared_duty_shifts sh LEFT JOIN shared_duty_delegations d ON d.shift_id=sh.id AND d.starts_at<=UTC_TIMESTAMP(6) AND d.ends_at>UTC_TIMESTAMP(6)
		WHERE sh.channel_id=? AND sh.starts_at<=UTC_TIMESTAMP(6) AND sh.ends_at>UTC_TIMESTAMP(6))
		SELECT g.tenant_id,g.app_id,g.user_id,g.grant_version,(SELECT u.display_name FROM users u WHERE u.tenant_id=g.tenant_id AND u.app_id=g.app_id AND u.id=g.user_id)`+
		mentionAudience+` AND EXISTS(SELECT 1 FROM officers o WHERE o.tenant_id=g.tenant_id AND o.app_id=g.app_id AND o.user_id=g.user_id AND o.grant_version=g.grant_version)
		ORDER BY g.app_id,g.user_id`, channel, channel, 0, 0)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []DutySeat{}
	for rows.Next() {
		var seat DutySeat
		if err = rows.Scan(&seat.TenantID, &seat.AppID, &seat.UserID, &seat.GrantVersion, &seat.DisplayName); err != nil {
			return nil, err
		}
		items = append(items, seat)
	}
	return items, rows.Err()
}

func (s *Store) CurrentDuty(ctx context.Context, session Session, channel uint64) ([]DutySeat, error) {
	tx, err := s.beginConversationWrite(ctx, session)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	a, err := lockSharedAccess(ctx, tx, session, channel, false)
	if err != nil {
		return nil, err
	}
	if a.Audience != "shared" {
		return nil, ErrNotFound
	}
	seats, err := dutySeats(ctx, tx, channel)
	if err != nil {
		return nil, err
	}
	return seats, tx.Commit()
}

func dutyAdmin(ctx context.Context, tx *sql.Tx, actor Scope, channel uint64, write bool) (uint64, error) {
	var link uint64
	err := tx.QueryRowContext(ctx, "SELECT link_id FROM shared_channels WHERE id=? AND audience='shared'", channel).Scan(&link)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	access, err := lockSharedAdminLink(ctx, tx, actor, link, write)
	if err != nil {
		return 0, err
	}
	if access.state != "active" || !access.live {
		return 0, ErrForbidden
	}
	if write && ((actor == access.host && access.hostFrozen) || (actor == access.peer && access.peerFrozen)) {
		return 0, ErrForbidden
	}
	return link, nil
}

// PlanDuty serializes changes with membership and channel writes on the partner link.
// Ranges are half open; retries of an identical shift return its original ID.
func (s *Store) PlanDuty(ctx context.Context, actor Scope, channel, parent uint64, in DutyShiftInput) (uint64, error) {
	if in.UserID == 0 || in.Starts.IsZero() || !in.Starts.Before(in.Ends) || in.Starts.Year() < 1000 || in.Ends.Year() > 9999 {
		return 0, ErrConflict
	}
	in.Starts = in.Starts.UTC().Truncate(time.Microsecond)
	in.Ends = in.Ends.UTC().Truncate(time.Microsecond)
	if !in.Starts.Before(in.Ends) {
		return 0, ErrConflict
	}
	if parent == 0 {
		if in.Desk == "" || len(in.Desk) > 64 || in.Zone == "" || in.Zone == "Local" || len(in.Zone) > 80 {
			return 0, ErrConflict
		}
		if _, err := time.LoadLocation(in.Zone); err != nil {
			return 0, ErrConflict
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	_, err = dutyAdmin(ctx, tx, actor, channel, true)
	if err != nil {
		return 0, err
	}
	var grant uint64
	err = tx.QueryRowContext(ctx, "SELECT g.grant_version"+mentionAudience+" AND g.tenant_id=? AND g.app_id=? AND g.user_id=? AND g.expires_at>=?",
		channel, 0, 0, actor.TenantID, actor.AppID, in.UserID, in.Ends).Scan(&grant)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	var id, user, version uint64
	var starts, ends time.Time
	zone := in.Zone
	if parent == 0 {
		err = tx.QueryRowContext(ctx, `SELECT id,user_id,grant_version,zone,starts_at,ends_at FROM shared_duty_shifts
			WHERE channel_id=? AND app_id=? AND desk_key=? AND starts_at<? AND ends_at>? LIMIT 1`,
			channel, actor.AppID, in.Desk, in.Ends, in.Starts).Scan(&id, &user, &version, &zone, &starts, &ends)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT user_id,starts_at,ends_at FROM shared_duty_shifts WHERE id=? AND channel_id=? AND tenant_id=? AND app_id=?`,
			parent, channel, actor.TenantID, actor.AppID).Scan(&user, &starts, &ends)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		if err != nil {
			return 0, err
		}
		if in.UserID == user || in.Starts.Before(starts) || in.Ends.After(ends) {
			return 0, ErrConflict
		}
		err = tx.QueryRowContext(ctx, `SELECT id,user_id,grant_version,starts_at,ends_at FROM shared_duty_delegations WHERE shift_id=? AND starts_at<? AND ends_at>? LIMIT 1`,
			parent, in.Ends, in.Starts).Scan(&id, &user, &version, &starts, &ends)
	}
	if err == nil {
		if user != in.UserID || grant != version || zone != in.Zone || !starts.Equal(in.Starts) || !ends.Equal(in.Ends) {
			return 0, ErrConflict
		}
		return id, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	var result sql.Result
	if parent == 0 {
		result, err = tx.ExecContext(ctx, `INSERT INTO shared_duty_shifts(channel_id,tenant_id,app_id,desk_key,user_id,grant_version,zone,starts_at,ends_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			channel, actor.TenantID, actor.AppID, in.Desk, in.UserID, grant, in.Zone, in.Starts, in.Ends)
	} else {
		result, err = tx.ExecContext(ctx, `INSERT INTO shared_duty_delegations(shift_id,user_id,grant_version,starts_at,ends_at) VALUES(?,?,?,?,?)`, parent, in.UserID, grant, in.Starts, in.Ends)
	}
	if err != nil {
		return 0, err
	}
	inserted, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	return uint64(inserted), tx.Commit()
}

func (s *Store) DutyRoster(ctx context.Context, actor Scope, channel, after uint64) ([]DutyShift, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = dutyAdmin(ctx, tx, actor, channel, false); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT sh.id,sh.desk_key,sh.user_id,sh.zone,sh.starts_at,sh.ends_at,
		d.id,d.user_id,d.starts_at,d.ends_at FROM (SELECT * FROM shared_duty_shifts WHERE channel_id=? AND tenant_id=? AND app_id=? AND id>?
		ORDER BY id LIMIT 50) sh LEFT JOIN shared_duty_delegations d ON d.shift_id=sh.id ORDER BY sh.id,d.starts_at`, channel, actor.TenantID, actor.AppID, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []DutyShift{}
	for rows.Next() {
		var shift DutyShift
		var id, user sql.NullInt64
		var starts, ends sql.NullTime
		if err = rows.Scan(&shift.ID, &shift.Desk, &shift.UserID, &shift.Zone, &shift.Starts, &shift.Ends, &id, &user, &starts, &ends); err != nil {
			return nil, err
		}
		if len(items) == 0 || items[len(items)-1].ID != shift.ID {
			items = append(items, shift)
		}
		if id.Valid {
			last := &items[len(items)-1]
			last.Delegations = append(last.Delegations, DutyDelegate{uint64(id.Int64), uint64(user.Int64), starts.Time, ends.Time})
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return items, tx.Commit()
}
