package admit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (a *Admission) openPromotedFlowRun(ctx context.Context, tx pgx.Tx, entry record.LineEntry, now time.Time) error {
	switch entry.Kind {
	case record.LineQueuedRoot, record.LineFirstPhase:
		return a.store.OpenFlowRun(ctx, tx, entry.Issue, now, "admission", entry.Holds)
	default:
		return nil
	}
}

func (a *Admission) UseFlowReadingReasons(read func(context.Context, pgx.Tx, time.Time) (map[string][]string, error)) {
	a.flowReadingReasons = read
}

func (a *Admission) FlowReadingReasons(ctx context.Context, tx pgx.Tx, at time.Time) (map[string][]string, error) {
	if a.flowReadingReasons == nil {
		return nil, nil
	}
	return a.flowReadingReasons(ctx, tx, at)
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
