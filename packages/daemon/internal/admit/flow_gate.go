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
