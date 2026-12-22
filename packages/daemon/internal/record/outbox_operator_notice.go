package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// OperatorNotice references the fault instead of taking an early copy of its evidence.
type OperatorNotice struct {
	FaultID int64 `json:"faultId"`
}

func (OperatorNotice) OutboxKind() OutboxKind { return OutboxKindOperatorNotice }

type OperatorNoticeEvidence struct {
	Issue    string          `json:"issue"`
	Kind     string          `json:"kind"`
	OpenedAt time.Time       `json:"openedAt"`
	Evidence json.RawMessage `json:"evidence"`
	Reason   string          `json:"-"`
}

func (n OperatorNotice) Read(ctx context.Context, tx pgx.Tx, project, issue string) (OperatorNoticeEvidence, error) {
	out := OperatorNoticeEvidence{Issue: issue}
	err := tx.QueryRow(ctx, `select kind, opened_at, evidence, coalesce(evidence->>'reason', '')
		from operator_faults where project = $1 and issue = $2 and id = $3`, project, issue, n.FaultID).
		Scan(&out.Kind, &out.OpenedAt, &out.Evidence, &out.Reason)
	if err != nil {
		return OperatorNoticeEvidence{}, fmt.Errorf("read operator fault %d for %s: %w", n.FaultID, issue, err)
	}
	return out, nil
}

func (s *Postgres) PendingOperatorNotices(ctx context.Context, tx pgx.Tx, project string) (int, error) {
	var count int
	err := tx.QueryRow(ctx, `select count(*) from outbox where project = $1 and kind = $2`, project, OutboxKindOperatorNotice).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count pending operator notices for %s: %w", project, err)
	}
	return count, nil
}
