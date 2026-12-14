package privacy

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type readerFunc func(context.Context, string) (dispatch.Privacy, error)

func (f readerFunc) ProjectPrivacy(ctx context.Context, project string) (dispatch.Privacy, error) {
	return f(ctx, project)
}

// joinedContext is a caller's context that says when the caller first watches for its end:
// watched closes the first time Done is asked for. Gate.read asks for it only where a caller waits
// on another caller's read in flight, so a closed watched is a caller joined to that read.
type joinedContext struct {
	context.Context
	once    sync.Once
	watched chan struct{}
}

func newJoinedContext(parent context.Context) *joinedContext {
	return &joinedContext{Context: parent, watched: make(chan struct{})}
}

func (c *joinedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.watched) })
	return c.Context.Done()
}

func TestFreshReadsAnOldStateBeforeItLetsWorkRun(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	var calls atomic.Int64
	fail := atomic.Bool{}
	g := New("ACME", readerFunc(func(context.Context, string) (dispatch.Privacy, error) {
		calls.Add(1)
		if fail.Load() {
			return dispatch.Privacy{}, errors.New("unavailable")
		}
		return dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPublic}, nil
	}), Options{Clock: clock})
	signal := g.Changed()
	if r := g.Fresh(t.Context()); r.Err != nil || r.Privacy.State != dispatch.PrivacyPublic {
		t.Fatalf("first read = %+v", r)
	}
	testwait.Receive(t, "the first privacy read", signal)
	clock.Advance(FreshFor)
	if r := g.Fresh(t.Context()); r.Err != nil || calls.Load() != 1 {
		t.Fatalf("a read exactly FreshFor old = %+v, calls %d", r, calls.Load())
	}
	clock.Advance(time.Second)
	fail.Store(true)
	signal = g.Changed()
	if why := g.LaunchHold(t.Context()); why != StateUnread {
		t.Fatalf("stale failed read holds with %q", why)
	}
	testwait.Receive(t, "the failed privacy read", signal)
	if calls.Load() != 2 || g.Last().Err == nil || !g.Last().At.Equal(clock.Now()) {
		t.Fatalf("last failed read = %+v, calls %d", g.Last(), calls.Load())
	}
}

// An answer is fresh for FreshFor from the moment its request began, whenever it arrives. One
// that arrives exactly FreshFor old still lets work out; one that arrives later holds it, for the
// caller whose read it was and for a caller that waited on that same read, while the gate keeps
// the late answer as its last state for every reader of that state. The next answer that
// arrives in time lets the work out again.
func TestAnAnswerThatArrivesOlderThanFreshForHoldsWork(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	public := dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPublic}
	var late atomic.Int64
	var held atomic.Bool
	entered, release := make(chan struct{}, 4), make(chan struct{})
	var asks atomic.Int64
	g := New("ACME", readerFunc(func(context.Context, string) (dispatch.Privacy, error) {
		asks.Add(1)
		if held.Load() {
			entered <- struct{}{}
			<-release
		}
		clock.Advance(time.Duration(late.Load()))
		return public, nil
	}), Options{Clock: clock})

	late.Store(int64(FreshFor))
	if why := g.LaunchHold(t.Context()); why != "" {
		t.Fatalf("an answer exactly FreshFor old when it arrived holds work with %q, want it let out", why)
	}

	clock.Advance(time.Second)
	late.Store(int64(FreshFor + time.Second))
	held.Store(true)
	asked := make(chan Reason, 1)
	go func() { asked <- g.LaunchHold(t.Context()) }()
	testwait.Receive(t, "the slow read to reach Dispatch", entered)
	// The second caller's context says when read first watches for its end, which read does only
	// once it has found the slow read in flight and waits on it. The slow read is held until then,
	// so this caller decides on that read's answer and never asks Dispatch itself.
	joined := newJoinedContext(t.Context())
	waited := make(chan Reason, 1)
	go func() { waited <- g.LaunchHold(joined) }()
	testwait.Receive(t, "a second caller to wait on the slow read", joined.watched)
	close(release)
	for _, caller := range []struct {
		who     string
		reasons <-chan Reason
	}{{"the caller whose read arrived late", asked}, {"a caller that waited on that read", waited}} {
		if why := testwait.Receive(t, caller.who+" to decide", caller.reasons); why != StateUnread {
			t.Fatalf("%s decided %q on an answer older than FreshFor, want %q", caller.who, why, StateUnread)
		}
	}
	if n := asks.Load(); n != 2 {
		t.Fatalf("Dispatch was asked %d times, want 2: the first read, then the slow read both callers shared", n)
	}
	if last := g.Last(); last.Err != nil || last.Privacy.State != dispatch.PrivacyPublic || clock.Now().Sub(last.At) <= FreshFor {
		t.Fatalf("the gate's last state is %+v at %s, want the late public answer kept as it arrived", last, clock.Now())
	}

	held.Store(false)
	late.Store(0)
	if why := g.LaunchHold(t.Context()); why != "" {
		t.Fatalf("an answer that arrived in time after a late one holds work with %q, want it let out", why)
	}
}

func TestThePrivacyGatePollsAndSignalsEveryRead(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	var calls atomic.Int64
	g := New("ACME", readerFunc(func(context.Context, string) (dispatch.Privacy, error) {
		calls.Add(1)
		return dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPublic}, nil
	}), Options{Clock: clock})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); g.Run(ctx) }()
	for n := int64(1); n <= 3; n++ {
		testwait.Eventually(t, "privacy read", func() bool { return calls.Load() == n })
		clock.AwaitArmed(t, "next privacy poll", 1)
		signal := g.Changed()
		clock.Advance(PollInterval)
		testwait.Receive(t, "the next privacy read, even when unchanged", signal)
	}
	cancel()
	testwait.Receive(t, "privacy polling stopped", done)
}

func TestANoDispatchGateIsPublicWithoutReadingOrHolding(t *testing.T) {
	t.Parallel()
	g := New("ACME", nil, Options{})
	g.SetProbePending(true)
	if r := g.Fresh(t.Context()); r.Err != nil || r.Privacy.State != dispatch.PrivacyPublic {
		t.Fatalf("no Dispatch = %+v", r)
	}
	if why := g.LaunchHold(t.Context()); why != "" {
		t.Fatalf("no Dispatch held by %q", why)
	}
}

func TestPrivacyLaunchHoldsIncludeTheProbeAndBothStoreFences(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		state          dispatch.Privacy
		private, probe bool
		want           Reason
	}{
		{name: "public", state: dispatch.Privacy{State: dispatch.PrivacyPublic}},
		{name: "probe", state: dispatch.Privacy{State: dispatch.PrivacyPublic}, probe: true, want: ProbePending},
		{name: "unconfiguredClosingBeforeFence", state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since}, want: StoreFencePending},
		{name: "unconfiguredClosingAfterFence", state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since, Confirmations: []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since}}}, want: PrivateLoginUnconfigured},
		{name: "unconfiguredPrivate", state: dispatch.Privacy{State: dispatch.PrivacyPrivate}, want: PrivateLoginUnconfigured},
		{name: "closingFence", state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since}, private: true, want: StoreFencePending},
		{name: "oldClosingFence", state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since, Confirmations: []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since.Add(-time.Second)}}}, private: true, want: StoreFencePending},
		{name: "closingReady", state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since, Confirmations: []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since}}}, private: true},
		{name: "private", state: dispatch.Privacy{State: dispatch.PrivacyPrivate}, private: true},
		{name: "returnFence", state: dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since}, want: ReturnPending},
		{name: "returnMissingDaemon", state: dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since, ReturnConfirmations: []dispatch.PrivacyReturnConfirmation{{Stopper: "store-fence", PublicSince: since}}}, want: ReturnPending},
		{name: "returnMissingStoreFence", state: dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since, ReturnConfirmations: []dispatch.PrivacyReturnConfirmation{{Stopper: "daemon", PublicSince: since}}}, want: ReturnPending},
		{name: "oldDaemonReturnFence", state: dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since, ReturnConfirmations: []dispatch.PrivacyReturnConfirmation{{Stopper: "daemon", PublicSince: since.Add(-time.Second)}, {Stopper: "store-fence", PublicSince: since}}}, want: ReturnPending},
		{name: "oldStoreReturnFence", state: dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since, ReturnConfirmations: []dispatch.PrivacyReturnConfirmation{{Stopper: "daemon", PublicSince: since}, {Stopper: "store-fence", PublicSince: since.Add(-time.Second)}}}, want: ReturnPending},
		{name: "returned", state: dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since, ReturnConfirmations: []dispatch.PrivacyReturnConfirmation{{Stopper: "daemon", PublicSince: since}, {Stopper: "store-fence", PublicSince: since}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := New("ACME", readerFunc(func(context.Context, string) (dispatch.Privacy, error) { return tc.state, nil }), Options{PrivateLoginConfigured: tc.private})
			g.SetProbePending(tc.probe)
			if why := g.LaunchHold(t.Context()); why != tc.want {
				t.Fatalf("hold = %q, want %q", why, tc.want)
			}
		})
	}
}

func TestAnUnconfiguredPrivateLoginIsReportedOncePerState(t *testing.T) {
	t.Parallel()
	var output testlog.Buffer
	state := dispatch.PrivacyClosing
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	g := New("ACME", readerFunc(func(context.Context, string) (dispatch.Privacy, error) {
		return dispatch.Privacy{Project: "ACME", State: state, ClosingSince: &since, Confirmations: []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since}}}, nil
	}), Options{Log: slog.New(slog.NewJSONHandler(&output, nil))})
	for _, next := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyClosing, dispatch.PrivacyPrivate, dispatch.PrivacyPrivate} {
		state = next
		g.Refresh(t.Context())
		if reason := g.PlacementHold(t.Context()); reason != PrivateLoginUnconfigured {
			t.Fatalf("ready %s without a private login holds by %q", state, reason)
		}
	}
	counts := map[dispatch.PrivacyState]int{}
	for line := range strings.Lines(output.String()) {
		var entry struct {
			Code    string                `json:"code"`
			Project string                `json:"project"`
			State   dispatch.PrivacyState `json:"state"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode privacy diagnostic: %v", err)
		}
		if entry.Code != "privateLoginUnconfigured" {
			continue
		}
		if entry.Project != "ACME" {
			t.Fatalf("private-login diagnostic project = %q, want ACME", entry.Project)
		}
		if entry.State != dispatch.PrivacyClosing && entry.State != dispatch.PrivacyPrivate {
			t.Fatalf("private-login diagnostic state = %q, want closing or private", entry.State)
		}
		counts[entry.State]++
	}
	for _, state := range []dispatch.PrivacyState{dispatch.PrivacyClosing, dispatch.PrivacyPrivate} {
		if counts[state] != 1 {
			t.Errorf("private-login diagnostics for %s = %d, want one", state, counts[state])
		}
	}
}
