package daemon

import (
	"context"
	"log/slog"
	"reflect"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type heldLaunch struct {
	claim   string
	armed   atomic.Bool
	entered chan struct{}
	let     chan struct{}
	release func()
}

func holdingLaunch(t *testing.T, sup *supervisor, token claim.Token) *heldLaunch {
	t.Helper()
	h := &heldLaunch{claim: string(token), entered: make(chan struct{}), let: make(chan struct{})}
	var once sync.Once
	h.release = func() { once.Do(func() { close(h.let) }) }
	t.Cleanup(h.release)
	sup.deps.Log = slog.New(heldLaunchLog{Handler: sup.deps.Log.Handler(), held: h})
	return h
}

type heldLaunchLog struct {
	slog.Handler
	held  *heldLaunch
	claim string
}

func (l heldLaunchLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	named := l.claim
	for _, attr := range attrs {
		if attr.Key == "claim" {
			named = attr.Value.String()
		}
	}
	return heldLaunchLog{Handler: l.Handler.WithAttrs(attrs), held: l.held, claim: named}
}

func (l heldLaunchLog) WithGroup(name string) slog.Handler {
	return heldLaunchLog{Handler: l.Handler.WithGroup(name), held: l.held, claim: l.claim}
}

func (l heldLaunchLog) Handle(ctx context.Context, line slog.Record) error {
	if line.Message == supervise.WakeRanMessage && l.claim == l.held.claim && l.held.armed.CompareAndSwap(true, false) {
		close(l.held.entered)
		<-l.held.let
	}
	return l.Handler.Handle(ctx, line)
}

func goroutineHeader() string {
	buf := make([]byte, 64)
	buf = buf[:goruntime.Stack(buf, false)]
	header, _, _ := strings.Cut(string(buf), "[")
	return header + "["
}

func frameOf(method any) string {
	return goruntime.FuncForPC(reflect.ValueOf(method).Pointer()).Name() + "("
}

var (
	stopRowFrame   = frameOf((*outbox).execute)
	claimReadFrame = frameOf((*supervise.Machine).Claim)
)

func waitsOnADecision(header string) bool {
	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = goruntime.Stack(buf, true)
	}
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.HasPrefix(g, header) {
			return strings.Contains(g, stopRowFrame) && strings.Contains(g, claimReadFrame)
		}
	}
	return false
}

func heldRetry(t *testing.T, held *heldLaunch, pair podPair) <-chan error {
	t.Helper()
	held.armed.Store(true)
	retried := make(chan error, 1)
	go func() {
		retried <- pair.waiting.Handle(context.Background(), supervise.RequestAskedRetry{Claim: pair.waitingToken, By: supervise.AskedByOperator})
	}()
	testwait.Receive(t, "the operator's retry of the tester to pass the wake gate", held.entered)
	if c := pair.waiting.View().Claim; c.State != supervise.StateFailed {
		t.Fatalf("the tester is published %s while its retry waits before its first write, want %s: the window this test is for",
			c.State, supervise.StateFailed)
	}
	return retried
}

func stopRacingARetry(t *testing.T, runner *outbox, held *heldLaunch, pair podPair, stop func() record.OutboxRow) error {
	t.Helper()
	ctx := context.Background()
	retried := heldRetry(t, held, pair)

	row := stop()
	done := make(chan error, 1)
	running := make(chan string, 1)
	go func() {
		running <- goroutineHeader()
		done <- runner.execute(ctx, row)
	}()
	header := testwait.Receive(t, "the stop row's goroutine to start", running)
	var stopped error
	returned := false
	testwait.Eventually(t, "the stop row to return, or to wait on the retry's decision", func() bool {
		select {
		case stopped = <-done:
			returned = true
			return true
		default:
			return waitsOnADecision(header)
		}
	})
	if returned {
		t.Fatalf("the stop row returned before the retry it races was let go, answering %v: it read the tester failed and gave up "+
			"while the retry's decision held the machine, so the retry would launch the claim the row was to stop", stopped)
	}
	t.Log("the stop row waits on the retry's decision")
	held.release()
	if err := testwait.Receive(t, "the operator's retry of the tester", retried); err != nil {
		t.Fatalf("retry the tester: %v", err)
	}
	return testwait.Receive(t, "the stop row", done)
}

const pauseHeldLine = "supervise: the project is paused; its gate holds this claim's launch"

func TestAStopRowStopsTheClaimARetryInFlightLaunches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  func(t *testing.T, r *podStopRig) record.OutboxRow
	}{
		{name: "the outbox's suspend row", row: testerSuspendRow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPodStopRig(t, podIssueRecord(), true)
			held := holdingLaunch(t, r.sup, mustClaimToken(t, pauseIssue, claim.RoleTester))
			pair := loadingPair(t, r.sup, supervise.StateFailed)

			if err := stopRacingARetry(t, r.runner, held, pair, func() record.OutboxRow { return tc.row(t, r) }); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			pair.wantStopped(t, r.rt, r.logs, supervise.StateQueued)
		})
	}

	t.Run("a pause's stop", func(t *testing.T) {
		p := newPauseRig(t)
		sup, rt := p.supervisor()
		p.pauses.supervisor = sup
		logs := podGated(sup)
		held := holdingLaunch(t, sup, mustClaimToken(t, pauseIssue, claim.RoleTester))
		pair := loadingPair(t, sup, supervise.StateFailed)

		// A pause stops no agent: it cancels the stop that an earlier daemon queued, without waiting for the
		// retry, and its gate holds the launch the retry then asks for.
		retried := heldRetry(t, held, pair)
		pause := p.pauseLegion()
		if err := podPauseRunner(p, sup).execute(context.Background(), testerPauseStopRow(t, pause.ID)); err != nil {
			t.Fatalf("the pause's stop: %v", err)
		}
		held.release()
		if err := testwait.Receive(t, "the operator's retry of the tester", retried); err != nil {
			t.Fatalf("retry the tester: %v", err)
		}
		pair.wantNeverStarted(t, rt, supervise.StateLaunching)
		if pod, paused := pair.testerLines(t, logs, waitsAtGateLine), pair.testerLines(t, logs, pauseHeldLine); pod != 0 || paused != 1 {
			t.Fatalf("the tester's launch waited at the pod's gate %d times and at the pause's %d times, want 0 and 1; log:\n%s",
				pod, paused, logs.String())
		}
		if got := p.stops(pause.ID, claim.RoleTester); len(got) != 0 {
			t.Fatalf("the tester's stops = %+v, want none: the pause read it failed", got)
		}
	})
}
