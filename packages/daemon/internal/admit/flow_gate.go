package admit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (a *Admission) openPromotedFlowRun(ctx context.Context, tx pgx.Tx, entry record.LineEntry, now time.Time) error {
	if entry.ReadyTaskWork || entry.Kind == record.LineQueuedRoot || entry.Kind == record.LineFirstPhase {
		return a.store.OpenFlowRun(ctx, tx, entry.Issue, now, "admission", entry.Holds)
	}
	return nil
}

func (a *Admission) FlowPendingVersion() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stamps
}

func (a *Admission) FlowPendingIssues() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) == 0 {
		return nil
	}
	keys := make([]string, 0, len(a.pending))
	for key := range a.pending {
		keys = append(keys, key)
	}
	return keys
}
