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
)

var errStartFailureRead = errors.New("start-failure store unavailable")

type failingStartFailureStore struct{ record.Store }

func (failingStartFailureStore) StartFailure(context.Context, pgx.Tx, string, string, int64, int64) (string, bool, error) {
	return "", false, errStartFailureRead
}

// If an outage carrier fails, earlier work/controller point transactions have
// already committed. The lanes report them, and leave the failed point's row
// in the outbox, unspent, for its retry.
func TestSweepReportsCommittedPointsBeforeACarrierFailure(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	r.clock.Advance(3880 * time.Second)
	records := record.NewStore()
	flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler))
	runner := r.daemonOf(workflowcore.Runner(r.pool, workflowcore.New(failingStartFailureStore{Store: records}, flow)), rigProject, r.clock)
	if n, err := runner.Sweep(t.Context()); n != 2 || !errors.Is(err, errStartFailureRead) {
		t.Fatalf("Sweep = %d, %v; want two committed points and the outage reader failure", n, err)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' = 'outage'`); n != 1 {
		t.Fatalf("unspent outage points = %d, want 1", n)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' in ('work', 'controller')`); n != 0 {
		t.Fatalf("already-delivered work/controller points = %d, want 0", n)
	}
}
