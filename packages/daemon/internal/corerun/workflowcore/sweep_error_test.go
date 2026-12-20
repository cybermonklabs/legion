package workflowcore_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var errStartFailureRead = errors.New("start-failure store unavailable")

type failingStartFailureStore struct{ record.Store }

func (failingStartFailureStore) StartFailure(context.Context, pgx.Tx, string, string, int64, int64) (string, bool, error) {
	return "", false, errStartFailureRead
}

// If a carrier fails, the point transactions before it have already committed. The lanes report
// them, and leave the failed point's row, and the rows after it, in the outbox, unspent, for their
// retry. The alert point reads the step's recorded start error, as the outage point does, so with
// that reader failing the work point commits and the alert point fails.
func TestSweepReportsCommittedPointsBeforeACarrierFailure(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	r.clock.Advance(2010 * time.Second)
	records := record.NewStore()
	flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	runner := r.daemonOf(workflowcore.Runner(r.facts, workflowcore.New(failingStartFailureStore{Store: records}, flow)), rigProject, r.clock)
	if n, err := runner.Sweep(t.Context()); n != 1 || !errors.Is(err, errStartFailureRead) {
		t.Fatalf("Sweep = %d, %v; want the committed work point and the start-error reader's failure", n, err)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' in ('alert', 'outage')`); n != 2 {
		t.Fatalf("unspent alert and outage points = %d, want 2", n)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' = 'work'`); n != 0 {
		t.Fatalf("already-delivered work points = %d, want 0", n)
	}
}
