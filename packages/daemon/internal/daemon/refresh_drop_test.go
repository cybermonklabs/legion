package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func staleIdleClaims(t *testing.T, n int) []supervise.Claim {
	t.Helper()
	project, _ := claim.ProjectToken("legion")
	var claims []supervise.Claim
	for i := range n {
		issue := fmt.Sprintf("LEGION-%d", i+1)
		token, err := claim.NewToken(project, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		claims = append(claims, supervise.Claim{
			Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateIdle, Session: "ses_" + issue, SessionFile: "/sessions/" + issue + ".jsonl",
			PluginContract: 1, Locator: pluginTestLocator(token),
		})
	}
	return claims
}

func grantedAfter(gate *supervise.RefreshGate, limit int) int {
	granted := 0
	for granted <= limit && gate.Admit() != nil {
		granted++
	}
	return granted
}

func TestARefreshPassTheStopHaltsGivesBackEveryCreditItCouldNotPost(t *testing.T) {
	t.Parallel()
	const rate = 8
	sup, _ := newPluginSupervisor(t, 24, true)
	claims := reportedSettled(t, sup, staleIdleClaims(t, rate)...)
	if _, err := sup.restore(t.Context(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	gate := supervise.NewRefreshGate(rate)
	admitted := 0
	s := &supervision{log: quietLogger(), supervisor: sup, claims: claims, plan: plan{pluginRelaunchable: true},
		refreshGate: gate,
		afterRefreshAdmit: func(claim.Token, *supervise.RefreshCredit) {
			admitted++
			if admitted == 1 {
				sup.halt()
			}
		}}

	s.refreshStalePlugins(context.Background(), s.claims, "sweep")

	if admitted != 1 {
		t.Fatalf("the pass admitted %d claims after its first admission halted supervision, want one", admitted)
	}
	if granted := grantedAfter(gate, rate); granted != rate {
		t.Fatalf("the gate granted %d admissions after a pass whose every post the stop dropped, want %d: each dropped post's credit goes back to the gate",
			granted, rate)
	}
}

func TestAStopAfterTheRefreshPassDeliveredItsPostsGivesBackEveryCreditTheyCarry(t *testing.T) {
	t.Parallel()
	const rate = 8
	sup, _ := newPluginSupervisor(t, 24, true)
	hold := make(chan struct{})
	var holding sync.WaitGroup
	holding.Add(rate)
	var letGoOnce sync.Once
	letGo := func() { letGoOnce.Do(func() { close(hold) }) }
	t.Cleanup(letGo)
	sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
		if timer, first := ev.(supervise.Timer); first && timer.Kind == supervise.TimerPromptRetry {
			holding.Done()
			<-hold
		}
	}
	claims := reportedSettled(t, sup, staleIdleClaims(t, rate)...)
	if _, err := sup.restore(t.Context(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	for _, c := range claims {
		if !sup.post(c.Token, supervise.Timer{Claim: c.Token, Kind: supervise.TimerPromptRetry}) {
			t.Fatalf("the event that holds %s's feed was not delivered", c.Token)
		}
	}
	testwait.Returns(t, "every machine's feed to take its first event", holding.Wait)

	gate := supervise.NewRefreshGate(rate)
	s := &supervision{log: quietLogger(), supervisor: sup, claims: claims, plan: plan{pluginRelaunchable: true},
		refreshGate: gate}
	s.refreshStalePlugins(context.Background(), s.claims, "sweep")
	if credit := gate.Admit(); credit != nil {
		credit.Release()
		t.Fatalf("the gate still grants after the pass, want its %d credits out on the posts waiting in the inboxes", rate)
	}

	sup.halt()
	letGo()
	testwait.Returns(t, "the supervisor's feeds to end after the halt", sup.feeding.Wait)

	if granted := grantedAfter(gate, rate); granted != rate {
		t.Fatalf("the gate granted %d admissions after a stop dropped the pass's %d delivered posts, want %d: each dropped post's credit goes back to the gate",
			granted, rate, rate)
	}
}

func TestARefreshPassSpendsNoCreditOnAClaimThatLeftTheLaneSinceItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		now    func(supervise.Claim) supervise.Claim
		posted bool
	}{
		{name: "its session ended since the snapshot", now: func(c supervise.Claim) supervise.Claim {
			c.State, c.Locator = supervise.StateQueued, nil
			return c
		}},
		{name: "in a turn since the snapshot", now: func(c supervise.Claim) supervise.Claim {
			c.State = supervise.StateWorking
			return c
		}, posted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newPluginSupervisor(t, 24, true)
			snapshot := reportedSettled(t, sup, staleIdleClaims(t, 2)...)
			first, second := snapshot[0].Token, snapshot[1].Token
			hold := make(chan struct{})
			var letGoOnce sync.Once
			letGo := func() { letGoOnce.Do(func() { close(hold) }) }
			t.Cleanup(letGo)
			var (
				mu   sync.Mutex
				took []supervise.StalePlugin
			)
			sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
				stale, ok := ev.(supervise.StalePlugin)
				if !ok || token != first {
					return
				}
				mu.Lock()
				took = append(took, stale)
				mu.Unlock()
				<-hold
			}
			restored := slices.Clone(snapshot)
			restored[0] = tc.now(restored[0])
			if _, err := sup.restore(t.Context(), restored); err != nil {
				t.Fatalf("restore: %v", err)
			}
			var admitted []claim.Token
			s := &supervision{log: quietLogger(), supervisor: sup, claims: snapshot, plan: plan{pluginRelaunchable: true},
				refreshGate: supervise.NewRefreshGate(1),
				afterRefreshAdmit: func(token claim.Token, _ *supervise.RefreshCredit) {
					admitted = append(admitted, token)
				}}

			s.refreshStalePlugins(context.Background(), snapshot, "sweep")

			if !slices.Equal(admitted, []claim.Token{second}) {
				t.Fatalf("the pass admitted %v, want only %s: %s is %s now, so the gate's one credit goes to the idle claim after it",
					admitted, second, first, restored[0].State)
			}
			if tc.posted {
				testwait.Eventually(t, "the first claim's feed to take the pass's post", func() bool {
					mu.Lock()
					defer mu.Unlock()
					return len(took) > 0
				})
			}
			letGo()
			sup.halt()
			testwait.Returns(t, "the supervisor's feeds to end after the halt", sup.feeding.Wait)
			mu.Lock()
			defer mu.Unlock()
			want := 0
			if tc.posted {
				want = 1
			}
			if len(took) != want {
				t.Fatalf("the first claim's feed took %d refresh posts, want %d", len(took), want)
			}
			if len(took) == 1 && took[0].Credit != nil {
				t.Fatalf("the claim in a turn was posted a credit, want none: its relaunch waits for the turn's end, which asks the gate itself")
			}
		})
	}
}

type refreshTimerRig struct {
	t      *testing.T
	sup    *supervisor
	rt     *fake.Runtime
	clock  *waveClock
	gate   *supervise.RefreshGate
	claim  supervise.Claim
	paused atomic.Int64
	due    time.Time
	late   func()
}

func newRefreshTimerRig(t *testing.T, pause bool, tune func(*supervisor), over bool) *refreshTimerRig {
	t.Helper()
	sup, rt := newPluginSupervisor(t, 24, true)
	r := &refreshTimerRig{t: t, sup: sup, rt: rt, clock: newWaveClock(), gate: supervise.NewRefreshGate(1)}
	r.clock.now = wakeOrigin
	sup.deps.Clock, sup.deps.RefreshGate = r.clock, r.gate
	if pause {
		r.paused.Store(7)
		sup.deps.Paused = func() (int64, bool) {
			id := r.paused.Load()
			return id, id != 0
		}
	} else {
		sup.deps.WakePace = parkedFor(r.clock, time.Minute)
	}
	c := staleIdleClaims(t, 1)[0]
	c.Over = over
	sup.deps.Conns.(*fake.Conns).Register(c.Token, fake.NewConn())
	r.claim = reportedWith(t, sup, settledAt(r.clock.Now()), c)[0]
	if tune != nil {
		tune(sup)
	}
	r.clock.advance(time.Second)
	if _, err := sup.restore(t.Context(), []supervise.Claim{r.claim}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	r.queue()
	return r
}

func (r *refreshTimerRig) drain() {
	r.t.Helper()
	done := make(chan struct{})
	r.sup.drained(r.claim.Token, done)
	testwait.Receive(r.t, "the member inbox to drain", done)
	held, _ := r.sup.supervisedMember(r.claim.Token)
	r.sup.waitIngress(held)
	done = make(chan struct{})
	r.sup.drained(r.claim.Token, done)
	testwait.Receive(r.t, "the ordered refresh decision", done)
}

func (r *refreshTimerRig) machine() *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(r.claim.Token)
	if !ok {
		r.t.Fatal("the refresh claim has no supervised machine")
	}
	return m
}

func (r *refreshTimerRig) refresh() {
	r.t.Helper()
	s := &supervision{log: quietLogger(), supervisor: r.sup, plan: plan{pluginRelaunchable: true}, refreshGate: r.gate}
	s.refreshStalePlugins(r.t.Context(), []supervise.Claim{r.machine().Published()}, "sweep")
	r.drain()
}

func (r *refreshTimerRig) queue() {
	r.t.Helper()
	r.refresh()
	r.due = r.clock.Now()
	if r.paused.Load() == 0 {
		waiting := r.machine().WaitingWake()
		if waiting == nil || waiting.Kind != supervise.WakePluginRefresh {
			r.t.Fatalf("the refresh has no paced wake: %+v", waiting)
		}
		r.due = waiting.At
	}
	r.clock.mu.Lock()
	defer r.clock.mu.Unlock()
	r.late = nil
	for _, timer := range r.clock.timers {
		if !timer.done && timer.due.Equal(r.due) {
			if r.late != nil {
				r.t.Fatal("more than one timer releases the waiting refresh")
			}
			r.late = timer.f
		}
	}
	if r.late == nil {
		r.t.Fatal("the waiting refresh has no timer callback")
	}
}

func (r *refreshTimerRig) release() {
	r.paused.Store(0)
	r.clock.advanceTo(r.due)
}

func (r *refreshTimerRig) block(ev supervise.Event) func() {
	r.t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	r.t.Cleanup(letGo)
	var holding sync.Once
	r.sup.beforeDecision = func(token claim.Token, got supervise.Event) {
		if token == r.claim.Token && fmt.Sprintf("%T", got) == fmt.Sprintf("%T", ev) {
			holding.Do(func() {
				close(entered)
				<-release
			})
		}
	}
	if !r.sup.post(r.claim.Token, ev) {
		r.t.Fatal("the member did not accept the event that holds its feed")
	}
	testwait.Receive(r.t, "the earlier event to be dequeued before Handle", entered)
	return letGo
}

func (r *refreshTimerRig) wantOriginal() {
	r.t.Helper()
	c := r.machine().Published()
	if c.Generation != r.claim.Generation || c.Locator == nil || c.Locator.Incarnation != r.claim.Locator.Incarnation {
		r.t.Fatalf("the queued refresh replaced the original launch: %+v", c)
	}
	if stops, resumes := r.rt.CallsOf("Stop"), r.rt.CallsOf("Resume"); len(stops) != 0 || len(resumes) != 0 {
		r.t.Fatalf("the held refresh made runtime calls: stops %+v, resumes %+v", stops, resumes)
	}
	if c.Budgets.LaunchFailures != 0 {
		r.t.Fatalf("the held refresh charged a launch failure: %+v", c.Budgets)
	}
}

func refreshOutcome(c supervise.Claim) string {
	return fmt.Sprintf("generation %d, state %s, locator %+v, pending %+v, budgets %+v",
		c.Generation, c.State, c.Locator, c.Pending, c.Budgets)
}

func TestAsyncRefreshTimersFollowQueuedTurnStarts(t *testing.T) {
	t.Parallel()
	for _, pause := range []bool{false, true} {
		t.Run(fmt.Sprintf("pause=%t", pause), func(t *testing.T) {
			t.Parallel()
			r := newRefreshTimerRig(t, pause, nil, false)
			letGo := r.block(supervise.StreamTurnStart{Claim: r.claim.Token})

			r.release()
			r.wantOriginal()
			letGo()
			r.drain()

			r.wantOriginal()
			if c := r.machine().Published(); c.State != supervise.StateWorking || c.PluginContract != 1 {
				t.Fatalf("the earlier start left %+v, want its original stale launch still working", c)
			}
			credit := r.gate.Admit()
			if credit == nil {
				t.Fatal("the held timer did not return its refresh credit")
			}
			credit.Release()
			r.clock.advance(time.Second)
			if !r.sup.post(r.claim.Token, supervise.StreamTurnEnd{Claim: r.claim.Token}) {
				t.Fatal("the turn's end was not posted")
			}
			r.drain()
			r.wantOriginal()
			r.clock.advance(time.Second)
			if !r.sup.post(r.claim.Token, supervise.StreamTurnStart{Claim: r.claim.Token}) ||
				!r.sup.post(r.claim.Token, supervise.StreamTurnEnd{Claim: r.claim.Token}) {
				t.Fatal("the fresh turn was not posted")
			}
			r.drain()
			r.clock.advance(time.Second)
			reportedWith(t, r.sup, settledAt(r.clock.Now()), r.machine().Published())
			r.refresh()
			if waiting := r.machine().WaitingWake(); waiting != nil {
				r.clock.advanceTo(waiting.At)
			}
			r.drain()

			if c := r.machine().Published(); c.Generation != 2 || c.Budgets.LaunchFailures != 0 {
				t.Fatalf("the later settled refresh left %+v, want one uncharged replacement", c)
			}
			if stops, resumes := r.rt.CallsOf("Stop"), r.rt.CallsOf("Resume"); len(stops) != 1 || len(resumes) != 1 {
				t.Fatalf("the later settled refresh made stops %+v and resumes %+v, want one of each", stops, resumes)
			}
		})
	}
}

func TestAsyncRefreshTimersReplaceAnIdleLaunchOnce(t *testing.T) {
	t.Parallel()
	for _, pause := range []bool{false, true} {
		t.Run(fmt.Sprintf("pause=%t", pause), func(t *testing.T) {
			t.Parallel()
			r := newRefreshTimerRig(t, pause, nil, false)
			r.release()
			r.drain()
			r.late()
			r.drain()
			if c := r.machine().Published(); c.Generation != 2 || c.Budgets.LaunchFailures != 0 {
				t.Fatalf("the idle refresh left %+v, want one uncharged replacement", c)
			}
			if stops, resumes := r.rt.CallsOf("Stop"), r.rt.CallsOf("Resume"); len(stops) != 1 || len(resumes) != 1 {
				t.Fatalf("the idle refresh made stops %+v and resumes %+v, want one of each", stops, resumes)
			}
			if granted := grantedAfter(r.gate, 1); granted != 1 {
				t.Fatalf("the finished refresh returned %d credits, want one", granted)
			}
		})
	}
}

func TestQueuedRefreshTimersRespectCancellation(t *testing.T) {
	t.Parallel()
	for _, current := range []bool{false, true} {
		t.Run(fmt.Sprintf("current registration=%t", current), func(t *testing.T) {
			t.Parallel()
			r := newRefreshTimerRig(t, false, nil, false)
			letGo := r.block(supervise.Timer{Claim: r.claim.Token, Kind: supervise.TimerPromptRetry})
			r.release()
			var ev supervise.Event = supervise.RequestStop{Claim: r.claim.Token, By: supervise.AskedByOperator}
			if current {
				ev = supervise.RequestRegister{Claim: r.claim.Token, Generation: r.claim.Generation, Session: r.claim.Session,
					SessionFile: r.claim.SessionFile, CapabilityHash: []byte("renewed"), PluginContract: 24}
			}
			if err := r.machine().Handle(t.Context(), ev); err != nil {
				t.Fatalf("cancel the queued refresh: %v", err)
			}
			before := len(r.rt.Calls())
			letGo()
			r.drain()
			r.late()
			r.drain()
			if got := len(r.rt.Calls()); got != before {
				t.Fatalf("the cancelled timer made %d runtime calls after cancellation, want none", got-before)
			}
			if c := r.machine().Published(); c.Generation != 1 {
				t.Fatalf("the cancelled timer changed the generation: %+v", c)
			}
		})
	}
}

func TestALateRefreshTimerCannotReachAReplacementMember(t *testing.T) {
	t.Parallel()
	r := newRefreshTimerRig(t, true, nil, true)
	old := r.machine()
	letGo := r.block(supervise.Timer{Claim: r.claim.Token, Kind: supervise.TimerPromptRetry})
	r.release()
	late := r.late
	if err := old.Handle(t.Context(), supervise.RequestStop{Claim: r.claim.Token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("stop the old member: %v", err)
	}
	if _, ok := r.sup.Machine(r.claim.Token); ok {
		t.Fatal("the stopped over claim kept its member")
	}
	c := r.claim
	c.Over = false
	reportedWith(t, r.sup, settledAt(r.clock.Now()), c)
	if _, err := r.sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore the successor: %v", err)
	}
	successor := r.machine()
	if successor == old {
		t.Fatal("the restored claim reused the old machine")
	}
	r.paused.Store(7)
	r.queue()
	r.paused.Store(0)
	before := len(r.rt.Calls())
	late()
	letGo()
	r.drain()
	if got := len(r.rt.Calls()); got != before {
		t.Fatalf("the old timer made %d runtime calls on the successor, want none", got-before)
	}
	if c := successor.Published(); c.Generation != 1 {
		t.Fatalf("the old timer changed the successor's waiting launch: %+v", c)
	}
	r.clock.advanceTo(r.due)
	r.drain()
	if resumes := r.rt.CallsOf("Resume"); len(resumes) != 1 {
		t.Fatalf("the successor's own timer resumed %+v, want one replacement", resumes)
	}
}

func TestAHaltWithARefreshTimerQueuedReturnsItsCredit(t *testing.T) {
	t.Parallel()
	r := newRefreshTimerRig(t, false, nil, false)
	letGo := r.block(supervise.Timer{Claim: r.claim.Token, Kind: supervise.TimerPromptRetry})
	r.release()
	r.sup.halt()
	letGo()
	testwait.Returns(t, "the halted member feed to finish", r.sup.feeding.Wait)
	r.late()
	if granted := grantedAfter(r.gate, 1); granted != 1 {
		t.Fatalf("the halted timer returned %d credits, want one", granted)
	}
	if resumes := r.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the halted timer resumed %+v, want no replacement", resumes)
	}
}

type refreshTimerCheck struct {
	supervise.Store
	err error
}

func (s *refreshTimerCheck) CheckLaunch(context.Context, supervise.Claim) error { return s.err }

func TestQueuedRefreshTimersKeepTimerErrorClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, message, level string
		err                  error
	}{
		{"launch waits", "supervise: a timer's relaunch waits again", "WARN", supervise.ErrLaunchWaits},
		{"start left", "supervise: a timer's decision ended its launch for a start its issue left", "DEBUG", supervise.ErrStartLeft},
		{"ordinary failure", "supervise: timer", "ERROR", errors.New("the launch check failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logged := &syncBuffer{}
			var check *refreshTimerCheck
			r := newRefreshTimerRig(t, false, func(sup *supervisor) {
				log := slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
				sup.log, sup.deps.Log = log, log
				check = &refreshTimerCheck{Store: sup.deps.Store}
				sup.deps.Store = check
			}, false)
			check.err = tc.err
			r.release()
			r.drain()
			r.wantOriginal()
			lines := loggedLines(t, logged.String(), tc.message)
			if len(lines) != 1 || lines[0]["level"] != tc.level || lines[0]["timer"] != "wake" {
				t.Fatalf("the timer failure logged %+v, want one %s timer line: %s", lines, tc.level, logged.String())
			}
			if lines := loggedLines(t, logged.String(), "supervise: an event failed"); len(lines) != 0 {
				t.Fatalf("the timer also logged event failures: %+v", lines)
			}
		})
	}
}

func TestRefreshTimerOrderingWaitsForAlreadyReadStreamEvents(t *testing.T) {
	t.Parallel()
	for _, pause := range []bool{false, true} {
		t.Run(fmt.Sprintf("pause=%t", pause), func(t *testing.T) {
			t.Parallel()
			r := newRefreshTimerRig(t, pause, nil, false)
			entered, released := make(chan struct{}), make(chan struct{})
			var markOnce sync.Once
			r.sup.streamOrdered = func(ctx context.Context) bool {
				markOnce.Do(func() { close(entered) })
				select {
				case <-released:
					return true
				case <-ctx.Done():
					return false
				}
			}
			fired := make(chan struct{})
			go func() {
				r.release()
				close(fired)
			}()
			testwait.Receive(t, "the timer's stream-ordering mark", entered)
			letGo := r.block(supervise.StreamTurnStart{Claim: r.claim.Token})
			close(released)
			testwait.Receive(t, "the timer callback to post behind the earlier start", fired)
			held, _ := r.sup.supervisedMember(r.claim.Token)
			r.sup.waitIngress(held)
			r.wantOriginal()
			letGo()
			r.drain()
			r.wantOriginal()
			if c := r.machine().Published(); c.State != supervise.StateWorking {
				t.Fatalf("the already-read start left %+v, want the original launch working", c)
			}
		})
	}
}

func TestRefreshSweepOrdersReplayedStartsBeforeItAdmitsAReplacement(t *testing.T) {
	t.Parallel()
	t.Run("offline-at-boot", func(t *testing.T) {
		t.Parallel()
		sup, rt := newPluginSupervisor(t, 24, true)
		c := reportedSettled(t, sup, staleIdleClaims(t, 1)...)[0]
		listening, stop := context.WithCancel(t.Context())
		listener, err := stream.Listen(listening, "tcp://127.0.0.1:0",
			func(string) (claim.Token, uint64, bool, bool, error) {
				return c.Token, c.Generation, false, true, nil
			}, stream.Options{RPCTimeout: time.Second, Log: quietLogger()})
		if err != nil {
			t.Fatal(err)
		}
		sup.deps.Conns = listener
		if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
			t.Fatal(err)
		}
		sup.streamOrdered = listener.PassOrdered
		s := &supervision{log: quietLogger(), supervisor: sup, stream: listener,
			plan: plan{pluginRelaunchable: true}, refreshGate: supervise.NewRefreshGate(1)}
		pumped := make(chan struct{})
		go func() {
			defer close(pumped)
			s.pump()
		}()
		t.Cleanup(func() { stop(); testwait.Receive(t, "the reconnect stream pump", pumped) })
		held, _ := sup.supervisedMember(c.Token)
		drain := func() {
			sup.waitIngress(held)
			done := make(chan struct{})
			sup.drained(c.Token, done)
			testwait.Receive(t, "the reconnect refresh decision", done)
		}
		s.refreshStalePlugins(t.Context(), []supervise.Claim{c}, "boot")
		drain()
		if got := held.machine.Published(); got.Generation != c.Generation || got.Locator == nil ||
			got.Locator.Incarnation != c.Locator.Incarnation || got.Budgets != c.Budgets ||
			len(rt.CallsOf("Stop")) != 0 || len(rt.CallsOf("Resume")) != 0 {
			t.Fatalf("offline boot refresh replaced its live worker: %s, calls %+v", refreshOutcome(got), rt.Calls())
		}
		credit := s.refreshGate.Admit()
		if credit == nil {
			t.Fatal("offline boot refresh consumed its credit")
		}
		credit.Release()
		peer, err := connectWaveTurn(listener.Addr(), "reconnect-boot", c.Token, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = peer.conn.Close() })
		conn, _ := listener.Conn(c.Token)
		if _, err := conn.GetState(t.Context()); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the reconnected worker's hello", listener.Drain(c.Token))
		s.refreshStalePlugins(t.Context(), []supervise.Claim{held.machine.Published()}, "sweep")
		drain()
		if got := held.machine.Published(); got.Generation != c.Generation+1 || got.Budgets != c.Budgets ||
			len(rt.CallsOf("Stop")) != 1 || len(rt.CallsOf("Resume")) != 1 {
			t.Fatalf("idle reconnect did not permit exactly one uncharged refresh: %s, calls %+v", refreshOutcome(got), rt.Calls())
		}
	})
	for _, paced := range []bool{false, true} {
		for _, foreground := range []string{"replayed-start", "unreported-start", "idle"} {
			t.Run(fmt.Sprintf("paced=%t/%s", paced, foreground), func(t *testing.T) {
				t.Parallel()
				sup, rt := newPluginSupervisor(t, 24, true)
				clock := newWaveClock()
				sup.deps.Clock = clock
				if paced {
					sup.deps.WakePace = lettingOutAtOnce(clock)
				}
				c := reportedWith(t, sup, settledAt(clock.Now()), staleIdleClaims(t, 1)...)[0]
				listening, stop := context.WithCancel(t.Context())
				listener, err := stream.Listen(listening, "tcp://127.0.0.1:0",
					func(string) (claim.Token, uint64, bool, bool, error) {
						return c.Token, c.Generation, false, true, nil
					}, stream.Options{RPCTimeout: time.Second, Log: quietLogger()})
				if err != nil {
					t.Fatal(err)
				}
				sup.deps.Conns = listener
				if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
					t.Fatal(err)
				}
				ordered, admitted := make(chan struct{}), make(chan struct{})
				var orderedOnce, admitOnce sync.Once
				sup.streamOrdered = func(ctx context.Context) bool {
					orderedOnce.Do(func() { close(ordered) })
					return listener.PassOrdered(ctx)
				}
				s := &supervision{log: quietLogger(), supervisor: sup, stream: listener,
					plan: plan{pluginRelaunchable: true}, refreshGate: supervise.NewRefreshGate(1)}
				s.afterRefreshAdmit = func(claim.Token, *supervise.RefreshCredit) {
					admitOnce.Do(func() { close(admitted) })
				}
				peer := dialWaveTurn(t, listener.Addr(), "sweep-boot", c.Token)
				if foreground != "unreported-start" {
					peer.mu.Lock()
					peer.running = false
					peer.mu.Unlock()
				}
				queued := listener.Drain(c.Token)
				conn, _ := listener.Conn(c.Token)
				if foreground == "replayed-start" {
					peer.send(shimwire.AgentStart{})
				}
				if _, err := conn.GetState(t.Context()); err != nil {
					t.Fatal(err)
				}
				gate, pumped := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(pumped)
					<-gate
					s.pump()
				}()
				var release sync.Once
				letGo := func() { release.Do(func() { close(gate) }) }
				t.Cleanup(func() { letGo(); stop(); testwait.Receive(t, "the sweep stream pump", pumped) })
				s.refreshStalePlugins(t.Context(), []supervise.Claim{c}, "sweep")
				select {
				case <-ordered:
				case <-admitted:
					held, _ := sup.supervisedMember(c.Token)
					sup.waitIngress(held)
					done := make(chan struct{})
					sup.drained(c.Token, done)
					testwait.Receive(t, "the premature sweep decision", done)
					m, _ := sup.Machine(c.Token)
					t.Fatalf("refresh replaced a replaying worker before listener ordering: generation %d, calls %+v",
						m.Published().Generation, rt.Calls())
				}
				if credit := s.refreshGate.Admit(); credit == nil {
					t.Fatal("the unproved sweep consumed refresh credit")
				} else {
					credit.Release()
				}
				letGo()
				testwait.Receive(t, "the queued stream hello", queued)
				held, _ := sup.supervisedMember(c.Token)
				sup.waitIngress(held)
				done := make(chan struct{})
				sup.drained(c.Token, done)
				testwait.Receive(t, "the ordered sweep decision", done)
				m, _ := sup.Machine(c.Token)
				if foreground == "idle" {
					if got := m.Published(); got.Generation != c.Generation+1 || got.Budgets != c.Budgets ||
						len(rt.CallsOf("Stop")) != 1 || len(rt.CallsOf("Resume")) != 1 {
						t.Fatalf("idle proof did not permit exactly one uncharged refresh: %s", refreshOutcome(got))
					}
					return
				}
				if got := m.Published(); got.Generation != c.Generation || got.Locator == nil ||
					got.Locator.Incarnation != c.Locator.Incarnation || got.Budgets != c.Budgets ||
					len(rt.CallsOf("Stop")) != 0 || len(rt.CallsOf("Resume")) != 0 {
					t.Fatalf("refresh replaced a replaying or foreground worker: %+v", got)
				}
				peer.endTurn()
				if _, err := conn.GetState(t.Context()); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the completed foreground turn", listener.Drain(c.Token))
				sup.waitIngress(held)
				clock.advance(time.Second)
				reportedWith(t, sup, settledAt(clock.Now()), m.Published())
				s.refreshStalePlugins(t.Context(), []supervise.Claim{m.Published()}, "sweep")
				sup.waitIngress(held)
				done = make(chan struct{})
				sup.drained(c.Token, done)
				testwait.Receive(t, "the later eligible sweep", done)
				if got := m.Published(); got.Generation != c.Generation+1 || got.Budgets != c.Budgets ||
					len(rt.CallsOf("Stop")) != 1 || len(rt.CallsOf("Resume")) != 1 {
					t.Fatalf("settled worker did not refresh once without another turn: %s", refreshOutcome(got))
				}
			})
		}
	}
}

type refreshStateConn struct {
	runtime.Conn
	state func(context.Context) (runtime.ConnState, error)
}

func (c *refreshStateConn) GetState(ctx context.Context) (runtime.ConnState, error) {
	return c.state(ctx)
}

func TestRefreshInquiriesKeepUnknownEvidenceAndFleetWaitsIndependent(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	rows := reportedSettled(t, sup, staleIdleClaims(t, 2)...)
	conns := sup.deps.Conns.(*fake.Conns)
	entered, cancelled := make(chan struct{}), make(chan struct{})
	conns.Register(rows[0].Token, &refreshStateConn{Conn: fake.NewConn(),
		state: func(ctx context.Context) (runtime.ConnState, error) {
			close(entered)
			<-ctx.Done()
			close(cancelled)
			return runtime.ConnState{}, ctx.Err()
		}})
	if _, err := sup.restore(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	sup.streamOrdered = func(context.Context) bool { return true }
	s := &supervision{log: quietLogger(), supervisor: sup, plan: plan{pluginRelaunchable: true},
		refreshGate: supervise.NewRefreshGate(2)}
	s.refreshStalePlugins(t.Context(), rows, "boot")
	testwait.Receive(t, "the first blocked foreground inquiry", entered)
	second, _ := sup.supervisedMember(rows[1].Token)
	sup.waitIngress(second)
	done := make(chan struct{})
	sup.drained(rows[1].Token, done)
	testwait.Receive(t, "the second worker's independent refresh", done)
	first, _ := sup.Machine(rows[0].Token)
	if got := first.Published(); got.Generation != rows[0].Generation {
		t.Fatalf("unknown evidence replaced the first worker: %+v", got)
	}
	if len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("the ready worker did not refresh while its peer's inquiry waited: %+v", rt.Calls())
	}
	sup.halt()
	testwait.Receive(t, "the member close to cancel its inquiry", cancelled)
	testwait.Returns(t, "the cancelled ingress and feeds", sup.feeding.Wait)
	if credits := grantedAfter(s.refreshGate.(*supervise.RefreshGate), 2); credits != 2 {
		t.Fatalf("the closed inquiries returned %d credits, want two", credits)
	}
}

func TestUnprovedRefreshWakeRetriesAndPreservesItsOwedTask(t *testing.T) {
	t.Parallel()
	for _, pause := range []bool{false, true} {
		t.Run(fmt.Sprintf("pause=%t", pause), func(t *testing.T) {
			t.Parallel()
			r := newRefreshTimerRig(t, pause, nil, false)
			conns := r.sup.deps.Conns.(*fake.Conns)
			conns.Remove(r.claim.Token)
			if pause {
				r.paused.Store(0)
				if err := r.machine().Handle(t.Context(), supervise.ResumePause{Claim: r.claim.Token, Pause: 7}); err != nil {
					t.Fatal(err)
				}
				r.drain()
			}
			const task = "inspect the pending production check"
			if err := r.machine().Handle(t.Context(), supervise.RequestDeliver{Claim: r.claim.Token, Task: task}); err != nil {
				t.Fatal(err)
			}
			r.wantOriginal()
			if pending := r.machine().Published().Pending; pending == nil || pending.Task != task || !pending.DeliveredAt.IsZero() {
				t.Fatalf("the stale worker did not retain its unsent operator task: %+v", pending)
			}
			r.release()
			r.drain()
			r.wantOriginal()
			if w := r.machine().WaitingWake(); w != nil {
				t.Fatalf("unproved WakePluginRefresh kept waiting: %+v", w)
			}
			credit := r.gate.Admit()
			if credit == nil {
				t.Fatal("unproved WakePluginRefresh returned no credit, want one")
			}
			if r.gate.Admit() != nil {
				t.Fatal("unproved WakePluginRefresh returned more than one credit, want one")
			}
			credit.Release()
			if pending := r.machine().Published().Pending; pending == nil || pending.Task != task || !pending.DeliveredAt.IsZero() {
				t.Fatalf("ending the unproved refresh wake lost its pending task: %+v", pending)
			}
			conns.Register(r.claim.Token, fake.NewConn())
			r.refresh()
			if w := r.machine().WaitingWake(); w != nil {
				r.clock.advanceTo(w.At)
				r.drain()
			}
			if got := r.machine().Published(); got.Generation != r.claim.Generation+1 ||
				got.Budgets.LaunchFailures != 0 || got.Pending == nil || got.Pending.Task != task {
				t.Fatalf("later proved sweep lost its task or failed to refresh: %s", refreshOutcome(got))
			}
			if len(r.rt.CallsOf("Stop")) != 1 || len(r.rt.CallsOf("Resume")) != 1 {
				t.Fatalf("the later proved sweep did not replace once: %+v", r.rt.Calls())
			}
		})
	}
}

func TestRefreshProofCannotSurviveConnectionChangesBeforeDecision(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"missing", "inquiry-failed", "during-inquiry", "before-decision"} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			sup, rt := newPluginSupervisor(t, 24, true)
			c := reportedSettled(t, sup, staleIdleClaims(t, 1)...)[0]
			conns := sup.deps.Conns.(*fake.Conns)
			conn := &refreshStateConn{Conn: fake.NewConn()}
			conn.state = func(context.Context) (runtime.ConnState, error) {
				if changed == "inquiry-failed" {
					return runtime.ConnState{}, errors.New("malformed or failed state answer")
				}
				if changed == "during-inquiry" {
					conns.Register(c.Token, fake.NewConn())
				}
				return runtime.ConnState{}, nil
			}
			conns.Register(c.Token, conn)
			if changed == "missing" {
				conns.Remove(c.Token)
			}
			if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
				t.Fatal(err)
			}
			if changed == "before-decision" {
				sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
					if _, stale := ev.(supervise.StalePlugin); stale {
						conns.Register(c.Token, fake.NewConn())
					}
				}
			}
			sup.streamOrdered = func(context.Context) bool { return true }
			s := &supervision{log: quietLogger(), supervisor: sup, plan: plan{pluginRelaunchable: true},
				refreshGate: supervise.NewRefreshGate(1)}
			s.refreshStalePlugins(t.Context(), []supervise.Claim{c}, "sweep")
			held, _ := sup.supervisedMember(c.Token)
			sup.waitIngress(held)
			done := make(chan struct{})
			sup.drained(c.Token, done)
			testwait.Receive(t, "the unproved refresh decision", done)
			m, _ := sup.Machine(c.Token)
			if got := m.Published(); got.Generation != c.Generation || got.Budgets != c.Budgets ||
				got.Locator == nil || got.Locator.Incarnation != c.Locator.Incarnation ||
				len(rt.CallsOf("Stop")) != 0 || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("unproved or changed connection replaced its process: %+v", got)
			}
			if credit := s.refreshGate.Admit(); credit == nil {
				t.Fatal("unproved refresh retained its credit")
			} else {
				credit.Release()
			}
		})
	}
}

func TestTurnEndRefreshOrdersTheNextStartBeforeReplacing(t *testing.T) {
	t.Parallel()
	for _, nextTurn := range []bool{false, true} {
		t.Run(fmt.Sprintf("next-turn=%t", nextTurn), func(t *testing.T) {
			t.Parallel()
			r := newRefreshTimerRig(t, false, nil, false)
			if !r.sup.post(r.claim.Token, supervise.StreamTurnStart{Claim: r.claim.Token}) {
				t.Fatal("the first turn was not posted")
			}
			r.drain()
			r.release()
			r.drain()
			r.wantOriginal()
			r.refresh()
			r.wantOriginal()
			marked, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			r.sup.streamOrdered = func(ctx context.Context) bool {
				once.Do(func() { close(marked) })
				select {
				case <-release:
					return true
				case <-ctx.Done():
					return false
				}
			}
			if !r.sup.post(r.claim.Token, supervise.StreamTurnEnd{Claim: r.claim.Token}) {
				t.Fatal("the first turn end was not posted")
			}
			testwait.Receive(t, "the deferred turn-end stream marker", marked)
			if nextTurn && !r.sup.post(r.claim.Token, supervise.StreamTurnStart{Claim: r.claim.Token}) {
				t.Fatal("the next turn start was not posted")
			}
			done := make(chan struct{})
			r.sup.drained(r.claim.Token, done)
			testwait.Receive(t, "facts before the deferred refresh", done)
			r.clock.advance(time.Second)
			reportedWith(t, r.sup, settledAt(r.clock.Now()), r.machine().Published())
			close(release)
			r.drain()
			if nextTurn {
				r.wantOriginal()
				if !r.sup.post(r.claim.Token, supervise.StreamTurnEnd{Claim: r.claim.Token}) {
					t.Fatal("the next turn end was not posted")
				}
				r.drain()
				r.clock.advance(time.Second)
				reportedWith(t, r.sup, settledAt(r.clock.Now()), r.machine().Published())
				r.refresh()
			}
			if waiting := r.machine().WaitingWake(); waiting != nil {
				r.clock.advanceTo(waiting.At)
				r.drain()
			}
			if got := r.machine().Published(); got.Generation != r.claim.Generation+1 ||
				got.Budgets != r.claim.Budgets || len(r.rt.CallsOf("Resume")) != 1 {
				t.Fatalf("settled turn-end refresh did not replace exactly once: %s", refreshOutcome(got))
			}
		})
	}
}

func TestActivePauseStopsWithoutForegroundProofAndEndedProcessResumes(t *testing.T) {
	t.Parallel()
	r := newRefreshTimerRig(t, true, nil, false)
	r.sup.deps.Conns.(*fake.Conns).Remove(r.claim.Token)
	r.clock.advance(0)
	r.drain()
	if got := r.machine().Published(); got.Generation != r.claim.Generation ||
		len(r.rt.CallsOf("Stop")) != 1 || len(r.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("unknown foreground state suppressed the active pause stop: %+v, calls %+v", got, r.rt.Calls())
	}
	r.paused.Store(0)
	if err := r.machine().Handle(t.Context(), supervise.ResumePause{Claim: r.claim.Token, Pause: 7}); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(0)
	r.drain()
	if got := r.machine().Published(); got.Generation != r.claim.Generation || len(r.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the pause's end alone resumed a worker that owes no work: %s, calls %+v", refreshOutcome(got), r.rt.Calls())
	}
	if err := r.machine().Handle(t.Context(), supervise.RequestSpawn{Claim: r.claim.Token}); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(0)
	r.drain()
	if got := r.machine().Published(); got.Generation != r.claim.Generation+1 ||
		got.Budgets.LaunchFailures != 0 || len(r.rt.CallsOf("Resume")) != 1 {
		t.Fatalf("ended process could not resume without foreground proof: %s, calls %+v", refreshOutcome(got), r.rt.Calls())
	}
}

func TestUnprovedRefreshWakeRestoresRegistrationTimeoutForHungWorker(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	clock := newWaveClock()
	clock.now = wakeOrigin
	gate := supervise.NewRefreshGate(1)
	sup.deps.Clock, sup.deps.RefreshGate = clock, gate
	sup.deps.WakePace = parkedFor(clock, time.Minute)
	c := staleIdleClaims(t, 1)[0]
	c.State = supervise.StateRegistered
	conns := sup.deps.Conns.(*fake.Conns)
	conns.Register(c.Token, fake.NewConn())
	c = reportedWith(t, sup, settledAt(clock.Now()), c)[0]
	clock.advance(time.Second)
	if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	drain := func() {
		done := make(chan struct{})
		sup.drained(c.Token, done)
		testwait.Receive(t, "the member inbox to drain", done)
		held, _ := sup.supervisedMember(c.Token)
		sup.waitIngress(held)
		done = make(chan struct{})
		sup.drained(c.Token, done)
		testwait.Receive(t, "the ordered refresh decision", done)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, plan: plan{pluginRelaunchable: true}, refreshGate: gate}
	s.refreshStalePlugins(t.Context(), []supervise.Claim{c}, "sweep")
	drain()
	m, _ := sup.Machine(c.Token)
	waiting := m.WaitingWake()
	if waiting == nil || waiting.Kind != supervise.WakePluginRefresh {
		t.Fatalf("the refresh has no parked wake: %+v", waiting)
	}
	conns.Remove(c.Token)
	clock.advanceTo(waiting.At)
	drain()
	if got := m.WaitingWake(); got != nil {
		t.Fatalf("unproved WakePluginRefresh kept waiting over hung worker: %+v", got)
	}
	if credits := grantedAfter(gate, 1); credits != 1 {
		t.Fatalf("unproved WakePluginRefresh returned %d credits, want one", credits)
	}
	for range 4 {
		clock.advance(30 * time.Minute)
		drain()
	}
	if got := m.Published(); got.Generation == c.Generation || len(rt.CallsOf("Resume")) == 0 {
		t.Fatalf("hung registered worker was not replaced after unproved refresh wake ended: %+v, calls %+v", got, rt.Calls())
	}
}

func TestUnprovedRefusedReregistrationWakeKeepsProbeRetry(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	clock := newWaveClock()
	clock.now = wakeOrigin
	sup.deps.Clock = clock
	sup.deps.WakePace = parkedFor(clock, time.Minute)
	c := staleIdleClaims(t, 1)[0]
	conns := sup.deps.Conns.(*fake.Conns)
	conns.Register(c.Token, fake.NewConn())
	c = reportedWith(t, sup, settledAt(clock.Now()), c)[0]
	clock.advance(time.Second)
	if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	drain := func() {
		done := make(chan struct{})
		sup.drained(c.Token, done)
		testwait.Receive(t, "the member inbox to drain", done)
		held, _ := sup.supervisedMember(c.Token)
		sup.waitIngress(held)
		done = make(chan struct{})
		sup.drained(c.Token, done)
		testwait.Receive(t, "the ordered refresh decision", done)
	}
	m, _ := sup.Machine(c.Token)
	err := m.Handle(t.Context(), supervise.RequestRegister{
		Claim: c.Token, Generation: c.Generation, Session: c.Session,
		SessionFile: c.SessionFile, CapabilityHash: []byte("renewed"), PluginContract: 1,
	})
	if err == nil {
		t.Fatal("stale re-registration with settled activity did not return stale refusal")
	}
	waiting := m.WaitingWake()
	if waiting == nil || waiting.Kind != supervise.WakeLaunch {
		t.Fatalf("refused stale re-registration wake = %+v, want WakeLaunch", waiting)
	}
	conns.Remove(c.Token)
	clock.advanceTo(waiting.At)
	drain()
	if got := m.WaitingWake(); got == nil || got.Kind != supervise.WakeLaunch {
		t.Fatalf("unproved WakeLaunch dropped early: %+v", got)
	}
	if got := m.Published(); got.Generation != c.Generation || len(rt.CallsOf("Resume")) != 0 {
		t.Fatalf("unproved WakeLaunch replaced the process: %+v", got)
	}
	conns.Register(c.Token, fake.NewConn())
	clock.advance(sup.deps.Timeouts.Probe)
	drain()
	if got := m.Published(); got.Generation != c.Generation+1 || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("retried WakeLaunch did not replace once after connection returned: %+v, calls %+v", got, rt.Calls())
	}
}

func TestLateOlderGenerationTimerCannotOverwriteNewerWaitingTimer(t *testing.T) {
	t.Parallel()
	sup, _ := newPluginSupervisor(t, 24, true)
	c := reportedSettled(t, sup, staleIdleClaims(t, 1)...)[0]
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	sup.deps.Conns.(*fake.Conns).Register(c.Token, &refreshStateConn{
		Conn: fake.NewConn(),
		state: func(ctx context.Context) (runtime.ConnState, error) {
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-release:
				return runtime.ConnState{}, nil
			case <-ctx.Done():
				return runtime.ConnState{}, ctx.Err()
			}
		},
	})
	if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	held, ok := sup.supervisedMember(c.Token)
	if !ok {
		t.Fatal("restored claim has no member")
	}
	sup.queueIngress(held, memberIngress{
		ctx: t.Context(), event: supervise.StalePlugin{Claim: c.Token, Trigger: "sweep", Generation: c.Generation, Incarnation: c.Locator.Incarnation},
		generation: c.Generation, incarnation: c.Locator.Incarnation,
	}, true)
	testwait.Receive(t, "the blocking ingress inquiry to start", entered)
	newer := memberIngress{
		ctx: t.Context(), event: supervise.Timer{Claim: c.Token, Kind: supervise.TimerWake, Generation: 2, Seq: 5},
		generation: 2, incarnation: "inc-2",
	}
	older := memberIngress{
		ctx: t.Context(), event: supervise.Timer{Claim: c.Token, Kind: supervise.TimerWake, Generation: 1, Seq: 3},
		generation: 1, incarnation: "inc-1",
	}
	sup.queueIngress(held, newer, true)
	sup.queueIngress(held, older, true)
	held.ingressMu.Lock()
	kept := held.ingress[0]
	held.ingressMu.Unlock()
	got, ok := kept.event.(supervise.Timer)
	if !ok || got.Seq != 5 || got.Generation != 2 || kept.generation != 2 {
		t.Fatalf("late older-generation timer overwrote newer waiting timer: kept %+v", kept)
	}
	if sameIngress(older, newer) {
		t.Fatal("older timer suppressed a newer cross-generation timer")
	}
	letGo()
	sup.waitIngress(held)
}

func (s *supervisor) membersSnapshot() []*member {
	var out []*member
	for _, held := range s.everyMember {
		out = append(out, held)
	}
	return out
}
