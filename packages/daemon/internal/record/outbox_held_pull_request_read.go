package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HeldPullRequestRead names the report whose handoff still needs a pull request read. Older
// reports may not identify a Dispatch record or version. The default task has no name.
type HeldPullRequestRead struct {
	Task       string `json:"task,omitempty"`
	Generation uint64 `json:"generation"`
	Commit     string `json:"commit"`
	Record     string `json:"record,omitempty"`
	Version    uint64 `json:"version,omitempty"`
}

func (HeldPullRequestRead) OutboxKind() OutboxKind { return OutboxKindHeldPullRequestRead }

// HeldPullRequestReadQueued is Store.HeldPullRequestReadQueued.
func (s *Postgres) HeldPullRequestReadQueued(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error) {
	if row.Kind != OutboxKindHeldPullRequestRead {
		return false, nil
	}
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and payload = $3::jsonb)`, row.Issue, string(row.Kind), string(row.Payload)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the held pull request read for %s is queued: %w", row.Issue, err)
	}
	return queued, nil
}
