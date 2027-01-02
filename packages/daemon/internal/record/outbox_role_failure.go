package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	RoleFailureStartFailed = "start_failed"
	RoleFailureProcessLost = "process_lost"
)

// RoleFailure is a queued failed start or lost process. Older daemons decode this payload strictly.
type RoleFailure struct {
	Kind    string     `json:"kind"`
	Role    claim.Role `json:"role"`
	Task    string     `json:"task,omitempty"`
	Session string     `json:"session,omitempty"`
	Cause   string     `json:"cause"`
	Detail  string     `json:"detail,omitempty"`
	Launch  uint64     `json:"launch"`
	At      time.Time  `json:"at"`
}

func (RoleFailure) OutboxKind() OutboxKind { return OutboxKindRoleFailure }

func (f RoleFailure) validate() error {
	if f.Kind != RoleFailureStartFailed && f.Kind != RoleFailureProcessLost {
		return fmt.Errorf("a role failure is a %s or a %s, not %q", RoleFailureStartFailed, RoleFailureProcessLost, f.Kind)
	}
	if f.Role == "" || f.Cause == "" || f.Launch == 0 || f.At.IsZero() {
		return fmt.Errorf("a role failure requires its role, cause, launch and time")
	}
	return nil
}

// RoleFailureTask keeps the binding or the observation needed to resolve it out of the queued payload.
type RoleFailureTask struct {
	Binding     string      `json:"binding,omitempty"`
	Claim       claim.Token `json:"claim,omitempty"`
	Incarnation string      `json:"incarnation,omitempty"`
	EndedAt     time.Time   `json:"ended_at,omitzero"`
	Detail      string      `json:"-"`
}

func NewRoleFailureOutboxRow(issue string, f RoleFailure, task RoleFailureTask, now time.Time) (OutboxRow, error) {
	row, err := NewOutboxRow(issue, f, now)
	if task != (RoleFailureTask{}) {
		// Older daemons can decode the payload but cannot publish it with task custody.
		row.Kind = OutboxKindRoleFailureWithTask
	}
	return row, err
}

// SaveRoleFailureTask replaces the private task record in the transaction that queues or locks its outbox row.
func SaveRoleFailureTask(ctx context.Context, tx pgx.Tx, rowID int64, ref RoleFailureTask) error {
	if ref == (RoleFailureTask{}) {
		return nil
	}
	encoded, err := json.Marshal(ref)
	if err != nil {
		return fmt.Errorf("encode the task of role failure row %d: %w", rowID, err)
	}
	var detail []byte
	if ref.Detail != "" {
		detail = []byte(ref.Detail)
	}
	changed, err := tx.Exec(ctx, `update outbox set role_failure_task = $2, role_failure_detail = $3 where id = $1`, rowID, encoded, detail)
	if err != nil {
		return fmt.Errorf("save the task of role failure row %d: %w", rowID, err)
	}
	if changed.RowsAffected() != 1 {
		return fmt.Errorf("save the task of role failure row %d: outbox row is missing", rowID)
	}
	return nil
}

// ReadRoleFailureTask returns no task record for an older row without one.
func ReadRoleFailureTask(ctx context.Context, tx pgx.Tx, rowID int64) (RoleFailureTask, error) {
	var ref RoleFailureTask
	var detail []byte
	err := tx.QueryRow(ctx, `select coalesce(role_failure_task, '{}'::jsonb), role_failure_detail from outbox where id = $1`, rowID).Scan(&ref, &detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoleFailureTask{}, nil
	}
	if err != nil {
		return RoleFailureTask{}, fmt.Errorf("read the task of role failure row %d: %w", rowID, err)
	}
	ref.Detail = string(detail)
	return ref, nil
}
