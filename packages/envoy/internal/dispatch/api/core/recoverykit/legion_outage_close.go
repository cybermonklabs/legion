package recoverykit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type OutageEndWrite struct {
	Project  string                                 `json:"-" dispatch:"private"`
	Issue    string                                 `json:"-" dispatch:"private"`
	Input    LegionOutageInput                      `json:"-" dispatch:"private"`
	Recovery RecoveryHandle[wirekit.OutageRecovery] `json:"-" dispatch:"private"`
}

func (o *OutageEndWrite) Prepare(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	current, _, found, err := ReadOutageItem(ctx, tx, o.Project, o.Input.Item)
	if err != nil {
		return false, err
	}
	if !found || current != issue {
		return false, fmt.Errorf("outage item %s/%d has no matching issue: %w", o.Project, o.Input.Item, pgx.ErrNoRows)
	}
	seen, err := ReadOutageEffect(ctx, tx, o.Project, o.Input)
	if err != nil || !seen {
		return false, err
	}
	answer := wirekit.LegionOutageRecord{Project: o.Project, Item: o.Input.Item, Issue: issue, Ended: true}
	return true, o.Recovery.Bind(ctx, tx, wirekit.OutageRecovery{Answer: answer})
}

func (o *OutageEndWrite) Queue(ctx context.Context, b *store.WriteBatch) error {
	b.Queue("end outage item", `update core_outage_items set ended = true, closed_at = coalesce(closed_at, now()) where project = $1 and item = $2`, o.Project, o.Input.Item)
	QueueOutageEffect(b, o.Project, o.Input)
	return o.Recovery.Queue(ctx, b, wirekit.OutageRecovery{Answer: wirekit.LegionOutageRecord{Project: o.Project, Item: o.Input.Item, Issue: o.Issue, Ended: true}})
}
