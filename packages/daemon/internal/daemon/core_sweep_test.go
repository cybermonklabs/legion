package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The core sweep runs at least once a minute and within the smallest work limit of the composed
// step's default limits (coredaemon.DefaultLimits), so a work point waits for its owner notice no
// longer than a period after it falls due. This reads the period a daemon with no override sweeps
// at (coreSweepPeriod), as the shipped binary runs it, and an override as given.
func TestTheCoreSweepRunsAtLeastEveryMinuteAndWithinTheSmallestWorkLimit(t *testing.T) {
	t.Parallel()
	limits := coredaemon.DefaultLimits()
	smallest := time.Duration(min(limits.WorkStart, limits.WorkDeliver, limits.WorkNotice)) * time.Millisecond
	if got := coreSweepPeriod(0); got <= 0 || got > time.Minute || got > smallest {
		t.Fatalf("the core sweep's period with no override = %s, want more than zero, at most a minute and at most the smallest work limit %s", got, smallest)
	}
	const override = 10 * time.Millisecond
	if got := coreSweepPeriod(override); got != override {
		t.Fatalf("the core sweep's period with an override of %s = %s, want the override as given", override, got)
	}
}

// errScriptedSweep is the failure scriptedCoreSweeper answers for its first sweeps.
var errScriptedSweep = errors.New("the scripted sweep failed")

// scriptedCoreSweeper is a workflow core runner whose first fail sweeps fail.
type scriptedCoreSweeper struct {
	mu    sync.Mutex
	fail  int
	calls int
}

func (s *scriptedCoreSweeper) Sweep(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls <= s.fail {
		return 0, errScriptedSweep
	}
	return 0, nil
}

func (s *scriptedCoreSweeper) read() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// The daemon's ticker of the core sweep (tickCoreSweep) sweeps on each tick, logs a sweep that
// fails and sweeps again on the next tick, and stops with the daemon: once its context ends it
// returns and sweeps no more.
func TestTheCoreSweepLogsAFailedSweepAndSweepsAgainUntilTheDaemonStops(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	const period = 5 * time.Millisecond
	w := &workflowRuntime{coreSweep: period, log: slog.New(slog.NewTextHandler(&logs, nil))}
	sweeper := &scriptedCoreSweeper{fail: 1}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	go func() { w.tickCoreSweepWith(ctx, sweeper); close(done) }()

	testwait.Eventually(t, "a sweep after the failed one", func() bool { return sweeper.read() >= 3 })
	if !strings.Contains(logs.String(), errScriptedSweep.Error()) {
		t.Fatalf("the log = %q, want the failed sweep's error in it", logs.String())
	}

	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the core sweep's ticker still ran ten seconds after the daemon stopped")
	}
	stopped := sweeper.read()
	time.Sleep(20 * period)
	if calls := sweeper.read(); calls != stopped {
		t.Fatalf("sweeps after the daemon stopped = %d, want none", calls-stopped)
	}
}
