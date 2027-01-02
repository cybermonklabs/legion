package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type sweepStall struct {
	*fake.Runtime
	sweeping chan struct{}
	release  chan struct{}
}

func newSweepStall(t *testing.T) *sweepStall {
	t.Helper()
	r := &sweepStall{Runtime: fake.NewRuntime(), sweeping: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(r.release) })
	return r
}

func (r *sweepStall) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	if grace == 0 {
		return r.Runtime.ReconcileOrphans(ctx, known, grace)
	}
	select {
	case r.sweeping <- struct{}{}:
	default:
	}
	<-r.release
	return nil
}

const sweepStallTick = 100 * time.Millisecond

const natsConnectionCloseBound = 5 * time.Second

const natsConnectionClosePoll = 50 * time.Millisecond

func TestRunClosesTheWorkflowsNATSConnectionWhenItsStopBudgetRunsOut(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	rt := newSweepStall(t)
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = repositoriesGitHub(t)
	o.orphanSweep = sweepStallTick
	o.stopBudget = time.Second
	rolestandin.Through(t, cfg.NatsURLs[0], cfg.Project, rigListener(t, cfg))
	before := testnats.Connections(t)

	cancel, done, logs := runLogging(t, cfg, o)
	select {
	case <-rt.sweeping:
	case err := <-done:
		t.Fatalf("run returned %v before its orphan sweep reached the runtime; log:\n%s", err, logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("the daemon's orphan sweep never reached the runtime; log:\n%s", logs)
	}

	took, stopLog := stopRun(t, cancel, done, logs, stopBound(o.stopBudget))

	t.Logf("stopped in %s with its orphan sweep waiting in the runtime", took)
	if logLine(stopLog, stoppedWaiting) == "" {
		t.Fatalf("the stop did not reach its budget, so this test proved nothing about the connection run leaves open; it logged:\n%s", stopLog)
	}
	var left []testnats.Connection
	closed := func() bool {
		left = nil
		for _, connection := range testnats.Connections(t) {
			if !slices.ContainsFunc(before, func(c testnats.Connection) bool { return c.CID == connection.CID }) {
				left = append(left, connection)
			}
		}
		return len(left) == 0
	}
	if !testwait.Holds(natsConnectionCloseBound, natsConnectionClosePoll, closed) {
		t.Fatalf("the daemon returned from run with its workflow connection open: %s later the NATS server still holds %d client connection(s) %v the daemon opened",
			natsConnectionCloseBound, len(left), left)
	}
}
