package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type SharedTaskCommand struct {
	Queue     string              `json:"queue"`
	Channel   uint64              `json:"channel_id"`
	Version   uint64              `json:"connection_version"`
	Operation string              `json:"operation"`
	Payload   *ServiceTaskPayload `json:"fields,omitempty"`
	Status    string              `json:"status,omitempty"`
}

type SharedTaskReceipt struct {
	Found      bool   `json:"found"`
	Rejected   bool   `json:"rejected,omitempty"`
	ExternalID string `json:"external_id"`
	Revision   uint64 `json:"revision"`
	Status     string `json:"status"`
}

type SharedTaskProvider interface {
	TaskRequest(context.Context, string, SharedTaskCommand) (SharedTaskReceipt, error)
}

type pendingSharedTask struct {
	id, channel, connection, source, grant uint64
	actor                                  Session
}

func (s *Store) DeliverNextSharedTask(ctx context.Context, provider SharedTaskProvider) (bool, error) {
	var job pendingSharedTask
	err := s.db.QueryRowContext(ctx, `SELECT id,channel_id,connection_version,source_seq,grant_version,origin_tenant,origin_app,
		origin_user,origin_device,credential_version FROM shared_tasks WHERE status IN ('queued','checking') AND next_attempt<=UTC_TIMESTAMP(6)
		ORDER BY next_attempt,id LIMIT 1`).Scan(&job.id, &job.channel, &job.connection, &job.source, &job.grant, &job.actor.TenantID,
		&job.actor.AppID, &job.actor.UserID, &job.actor.DeviceID, &job.actor.CredentialVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, s.deliverSharedTask(ctx, provider, job)
}

func (s *Store) deliverSharedTask(ctx context.Context, provider SharedTaskProvider, job pendingSharedTask) error {
	tx, err := s.beginConversationWrite(ctx, job.actor)
	if errors.Is(err, ErrUnauthorized) {
		_, err = s.db.ExecContext(ctx, `UPDATE shared_tasks SET status='cancelled',changed_at=UTC_TIMESTAMP(6),
			payload=JSON_REMOVE(payload,'$.excerpt','$.attachment_references')
			WHERE id=? AND status IN ('queued','checking')`, job.id)
		return err
	}
	if err != nil {
		return err
	}
	defer tx.Rollback()
	link, err := taskLink(ctx, tx, job.channel, true)
	if err != nil {
		return err
	}
	connection, err := readTaskConnection(ctx, tx, job.channel, link)
	if err != nil {
		return err
	}
	if !connection.Active || connection.Version != job.connection {
		return cancelSharedTask(ctx, tx, job.id)
	}
	a, err := lockSharedAccess(ctx, tx, job.actor, job.channel, true)
	if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) || (err == nil && a.version != job.grant) {
		return cancelSharedTask(ctx, tx, job.id)
	}
	if err != nil {
		return err
	}
	if _, _, err = readTaskSource(ctx, tx, a, job.source); errors.Is(err, ErrNotFound) {
		return cancelSharedTask(ctx, tx, job.id)
	}
	if err != nil {
		return err
	}
	command := SharedTaskCommand{Queue: connection.Queue, Channel: job.channel, Version: job.connection}
	var raw []byte
	var attempts int
	err = tx.QueryRowContext(ctx, `SELECT operation,payload,attempts FROM shared_tasks
		WHERE id=? AND status IN ('queued','checking') AND next_attempt<=UTC_TIMESTAMP(6) FOR UPDATE`, job.id).
		Scan(&command.Operation, &raw, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	receipt, requestErr := provider.TaskRequest(ctx, "result", command)
	if requestErr == nil && !receipt.Found && !receipt.Rejected {
		var fields ServiceTaskPayload
		if err = json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		command.Payload = &fields
		receipt, requestErr = provider.TaskRequest(ctx, "create", command)
	}
	if requestErr == nil && receipt.Rejected && !receipt.Found {
		_, err = tx.ExecContext(ctx, `UPDATE shared_tasks SET status='failed',changed_at=UTC_TIMESTAMP(6),
			payload=JSON_REMOVE(payload,'$.excerpt','$.attachment_references') WHERE id=?`, job.id)
		if err != nil {
			return err
		}
	} else if requestErr == nil && receipt.Found && receipt.Revision > 0 && receipt.ExternalID != "" && validSharedTaskStatus(receipt.Status) {
		if err = applySharedTaskReceipt(ctx, tx, job.id, receipt); err != nil {
			return err
		}
	} else {
		delay := min(300, 1<<min(attempts, 9))
		_, err = tx.ExecContext(ctx, `UPDATE shared_tasks SET status='checking',attempts=attempts+1,changed_at=UTC_TIMESTAMP(6),
			next_attempt=TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(6)) WHERE id=?`, delay, job.id)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func cancelSharedTask(ctx context.Context, tx *sql.Tx, id uint64) error {
	_, err := tx.ExecContext(ctx, `UPDATE shared_tasks SET status='cancelled',changed_at=UTC_TIMESTAMP(6),
		payload=JSON_REMOVE(payload,'$.excerpt','$.attachment_references')
		WHERE id=? AND status IN ('queued','checking')`, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func validSharedTaskStatus(status string) bool {
	return status == "accepted" || status == "in_progress" || status == "completed"
}

func applySharedTaskReceipt(ctx context.Context, tx *sql.Tx, id uint64, receipt SharedTaskReceipt) error {
	if !receipt.Found || receipt.Rejected || receipt.Revision == 0 || receipt.ExternalID == "" || !validSharedTaskStatus(receipt.Status) {
		return ErrConflict
	}
	var revision uint64
	var external *string
	var status string
	err := tx.QueryRowContext(ctx, `SELECT external_version,external_id,status FROM shared_tasks WHERE id=? FOR UPDATE`, id).
		Scan(&revision, &external, &status)
	if err != nil {
		return err
	}
	if status == "cancelled" || (external != nil && *external != receipt.ExternalID) {
		return ErrConflict
	}
	if receipt.Revision == revision && status != "closed" && receipt.Status != status {
		return ErrConflict
	}
	if receipt.Revision <= revision || status == "closed" {
		return nil
	}
	if (status == "completed" && receipt.Status != "completed") || (status == "in_progress" && receipt.Status == "accepted") {
		return ErrConflict
	}
	_, err = tx.ExecContext(ctx, `UPDATE shared_tasks SET external_id=?,external_version=?,status=?,changed_at=UTC_TIMESTAMP(6),
		payload=JSON_REMOVE(payload,'$.excerpt','$.attachment_references') WHERE id=?`,
		receipt.ExternalID, receipt.Revision, receipt.Status, id)
	return conflict(err)
}

func (s *Store) ApplySharedTaskCallback(ctx context.Context, channel, version uint64, operation string, receipt SharedTaskReceipt) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	link, err := taskLink(ctx, tx, channel, true)
	if err != nil {
		return err
	}
	connection, err := readTaskConnection(ctx, tx, channel, link)
	if err != nil {
		return err
	}
	if !connection.Active || connection.Version != version {
		return ErrConflict
	}
	var id uint64
	err = tx.QueryRowContext(ctx, `SELECT id FROM shared_tasks WHERE channel_id=? AND connection_version=? AND operation=?`,
		channel, version, operation).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err = applySharedTaskReceipt(ctx, tx, id, receipt); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ChangeSharedTaskStatus(ctx context.Context, session Session, channel, id uint64, status string, provider SharedTaskProvider) (SharedTask, error) {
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
	out, err = scanSharedTask(tx.QueryRowContext(ctx, "SELECT "+sharedTaskColumns+" FROM shared_tasks t WHERE channel_id=? AND id=? FOR UPDATE", channel, id))
	if err != nil {
		return out, err
	}
	if err = checkSharedReference(ctx, tx, a, out.Source, false); err != nil {
		return out, err
	}
	if out.AssigneeApp != session.AppID {
		return out, ErrForbidden
	}
	if status == out.Status {
		return out, tx.Commit()
	}
	if status == "closed" && (out.Status == "completed" || out.Status == "failed") {
		_, err = tx.ExecContext(ctx, `UPDATE shared_tasks SET status='closed',changed_at=UTC_TIMESTAMP(6) WHERE id=?`, id)
	} else if out.ExternalID != nil && ((status == "in_progress" && out.Status == "accepted") ||
		(status == "completed" && (out.Status == "accepted" || out.Status == "in_progress"))) {
		link, linkErr := taskLink(ctx, tx, channel, false)
		if linkErr != nil {
			return out, linkErr
		}
		connection, connectionErr := readTaskConnection(ctx, tx, channel, link)
		if connectionErr != nil {
			return out, connectionErr
		}
		if !connection.Active || connection.Version != out.Version {
			return out, ErrConflict
		}
		var operation string
		if err = tx.QueryRowContext(ctx, "SELECT operation FROM shared_tasks WHERE id=?", id).Scan(&operation); err != nil {
			return out, err
		}
		receipt, requestErr := provider.TaskRequest(ctx, "status", SharedTaskCommand{Queue: connection.Queue, Channel: channel,
			Version: out.Version, Operation: operation, Status: status})
		if requestErr != nil {
			return out, requestErr
		}
		if receipt.Status != status {
			return out, ErrConflict
		}
		err = applySharedTaskReceipt(ctx, tx, id, receipt)
	} else {
		return out, ErrConflict
	}
	if err != nil {
		return out, err
	}
	out, err = scanSharedTask(tx.QueryRowContext(ctx, "SELECT "+sharedTaskColumns+" FROM shared_tasks t WHERE id=?", id))
	if err != nil {
		return out, err
	}
	if out.Status != status {
		return out, ErrConflict
	}
	return out, tx.Commit()
}
