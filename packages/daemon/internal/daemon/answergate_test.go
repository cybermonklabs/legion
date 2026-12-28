package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type gatedAnswerEngine struct {
	attempts   chan string
	registered chan struct{}
	release    chan struct{}
	returned   chan struct{}
	finish     sync.Once
	ended      atomic.Bool
}

func (e *gatedAnswerEngine) unblock() { e.finish.Do(func() { close(e.release) }) }

func (e *gatedAnswerEngine) End(session string) bool {
	select {
	case e.attempts <- session:
	default:
	}
	select {
	case <-e.registered:
	default:
		return false
	}
	e.unblock()
	<-e.returned
	e.ended.Store(true)
	return true
}

const gateToken = claim.Token("legion-legion-legion-9-tester")

// launchChecks is the store under the gate: it records each start's check and refuses as told.
type launchChecks struct {
	supervise.Store
	mu      sync.Mutex
	checked []uint64
	refuse  error
}

func (s *launchChecks) CheckLaunch(_ context.Context, c supervise.Claim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checked = append(s.checked, c.Generation)
	return s.refuse
}

// claimViews is the machine's View as the gate reads it, set by the test.
type claimViews struct {
	mu   sync.Mutex
	view supervise.ClaimView
}

func (v *claimViews) get(token claim.Token) (supervise.ClaimView, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.view, token == gateToken
}

func (v *claimViews) set(state supervise.ClaimState, generation uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.view.State, v.view.Generation = state, generation
}

func newTestGate(t *testing.T) (*answerGate, *launchChecks, *claimViews) {
	t.Helper()
	inner := &launchChecks{}
	views := &claimViews{view: supervise.ClaimView{Claim: supervise.Claim{Token: gateToken, Session: "ses_tester", State: supervise.StateQueued, Generation: 3}}}
	gate := newAnswerGate(inner, views.get)
	return gate, inner, views
}

func TestAStartEndsAnAnswerThatRegistersAfterTheWriteEnters(t *testing.T) {
	t.Parallel()
	gate, inner, views := newTestGate(t)
	engine := &gatedAnswerEngine{attempts: make(chan string, 1), registered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	gate.engine = engine
	entered, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := gate.Write(gateToken, "ses_older", func() error {
			close(entered)
			<-engine.release
			close(engine.returned)
			return nil
		})
		finished <- err
	}()
	ctx := testwait.Context(t)
	t.Cleanup(engine.unblock)
	testwait.Receive(t, "the answer writer to enter", entered)
	start := make(chan error, 1)
	go func() { start <- gate.CheckLaunch(ctx, views.view.Claim) }()
	if got := testwait.Receive(t, "End before the answer registered", engine.attempts); got != "ses_older" {
		t.Fatalf("End(%q), want the writing session, ses_older", got)
	}
	close(engine.registered)
	if err := testwait.Receive(t, "the start check after End", start); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the writer to leave", finished); err != nil {
		t.Fatal(err)
	}
	if !engine.ended.Load() || len(inner.checked) != 1 || !gate.Running(gateToken, "ses_tester") {
		t.Fatalf("End returned=%t, checks=%v, Running=%t", engine.ended.Load(), inner.checked, gate.Running(gateToken, "ses_tester"))
	}
	views.set(supervise.StateQueued, 4)
	if gate.Running(gateToken, "ses_tester") {
		t.Fatal("the stopped generation is still marked running")
	}
}

func TestACanceledStartCannotPassAnActiveWriter(t *testing.T) {
	t.Parallel()
	gate, inner, views := newTestGate(t)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = gate.Write(gateToken, "ses_tester", func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	testwait.Receive(t, "the writer to enter", entered)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := gate.CheckLaunch(ctx, views.view.Claim)
	close(release)
	testwait.Receive(t, "the writer to leave", done)
	if !errors.Is(err, context.Canceled) || len(inner.checked) != 0 || gate.Running(gateToken, "ses_tester") {
		t.Fatalf("canceled launch: error=%v, checks=%v, Running=%t", err, inner.checked, gate.Running(gateToken, "ses_tester"))
	}
}

func TestTwoWritesOnOneClaimTakeTurns(t *testing.T) {
	t.Parallel()
	gate, _, _ := newTestGate(t)
	first, release := make(chan struct{}), make(chan struct{})
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := gate.Write(gateToken, "ses_tester", func() error { close(first); <-release; return nil })
		firstDone <- err
	}()
	testwait.Receive(t, "the first writer", first)
	go func() {
		ran, err := gate.Write(gateToken, "ses_older", func() error {
			select {
			case <-release:
				return nil
			default:
				return errors.New("second writer passed the first")
			}
		})
		if !ran {
			err = errors.New("second writer was refused")
		}
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		close(release)
		t.Fatalf("second writer finished before the first: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for _, done := range []chan error{firstDone, secondDone} {
		if err := testwait.Receive(t, "the serialized writer", done); err != nil {
			t.Fatal(err)
		}
	}
}

// A start the store underneath refuses starts nothing, so the conversation stays the loop's; a
// live claim runs its current conversation and not an older one a newer session replaced.
func TestARefusedStartAndAnOlderConversationLeaveTheLoopItsWrite(t *testing.T) {
	t.Parallel()
	gate, inner, views := newTestGate(t)
	inner.refuse = errors.New("the tree's cleanup is reserved")
	if err := gate.CheckLaunch(context.Background(), views.view.Claim); !errors.Is(err, inner.refuse) {
		t.Fatalf("launch check = %v; want the store refusal %v", err, inner.refuse)
	}
	if len(inner.checked) != 1 {
		t.Fatalf("store checked %d launches; want one", len(inner.checked))
	}
	if gate.Running(gateToken, "ses_tester") {
		t.Fatal("a refused start marked the claim started")
	}
	views.set(supervise.StateWorking, 4)
	if !gate.Running(gateToken, "ses_tester") || gate.Running(gateToken, "ses_older") {
		t.Fatal("a working claim must run its current conversation and no older one")
	}
	if ran, err := gate.Write(gateToken, "ses_older", func() error { return nil }); !ran || err != nil {
		t.Fatalf("a write to an older conversation = %t, %v; want it written", ran, err)
	}
}

func TestTheGateHoldsAReleasedClaimsConversationAndNoOtherStoppedOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    supervise.ClaimState
		closed   bool
		released bool
	}{
		{name: "released", state: supervise.StateQueued, released: true},
		{name: "stopped by the workflow", state: supervise.StateQueued},
		{name: "failed", state: supervise.StateFailed},
		{name: "closed", state: supervise.StateFailed, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			views := &claimViews{view: supervise.ClaimView{Claim: supervise.Claim{Token: gateToken, Session: "ses_tester", State: tc.state, ProjectReleaseStopped: tc.released, Generation: 3}}}
			gate := newAnswerGate(&launchChecks{}, func(token claim.Token) (supervise.ClaimView, bool) {
				view, ok := views.get(token)
				return view, ok && !tc.closed
			})
			if gate.Running(gateToken, "ses_tester") || gate.Released(gateToken, "ses_tester") != tc.released || gate.Released(gateToken, "ses_older") {
				t.Fatalf("for the claim %s %s: Running %t, Released %t, Released of an older session %t; want it not running and released %t, and no older session released",
					gateToken, tc.state, gate.Running(gateToken, "ses_tester"), gate.Released(gateToken, "ses_tester"),
					gate.Released(gateToken, "ses_older"), tc.released)
			}
			wrote := false
			ran, err := gate.Write(gateToken, "ses_tester", func() error { wrote = true; return nil })
			if err != nil || !ran || !wrote {
				t.Fatalf("Append for the claim %s %s = %t, %v, wrote %t; want it written", gateToken, tc.state, ran, err, wrote)
			}
			if !tc.released {
				return
			}
			if err := gate.CheckLaunch(context.Background(), views.view.Claim); err != nil {
				t.Fatal(err)
			}
			if !gate.Running(gateToken, "ses_tester") || gate.Released(gateToken, "ses_tester") {
				t.Fatal("the released claim's start passed its check and the gate still says it is released and not running")
			}
			if ran, err := gate.Write(gateToken, "ses_tester", func() error { return nil }); ran || err != nil {
				t.Fatalf("an append after the released claim's start = %t, %v; want nothing written", ran, err)
			}
		})
	}
}

func newGateMachine(t *testing.T, c supervise.Claim, tune func(*supervise.Deps)) (*supervise.Machine, *answerGate, *launchChecks, *fake.Runtime) {
	t.Helper()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	inner := &launchChecks{Store: sup.deps.Store}
	gate := newAnswerGate(inner, func(token claim.Token) (supervise.ClaimView, bool) {
		if m, ok := sup.supervisedMachine(token); ok {
			return m.View(), true
		}
		return supervise.ClaimView{}, false
	})
	sup.deps.Store = gate
	if tune != nil {
		tune(&sup.deps)
	}
	if _, err := gate.PutClaim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
		t.Fatal(err)
	}
	m, ok := sup.Machine(c.Token)
	if !ok {
		t.Fatalf("the supervisor has no machine for %s", c.Token)
	}
	return m, gate, inner, rt
}

func gateMachineClaim(state supervise.ClaimState) supervise.Claim {
	return supervise.Claim{
		Token: gateToken, Project: "legion", Tree: "LEGION-9", Issue: "LEGION-9", Role: claim.RoleTester,
		State: state, Generation: 3, Session: "ses_tester", SessionFile: "tester.jsonl", PluginContract: 24,
	}
}

func wantGateStopped(t *testing.T, view supervise.ClaimView, c supervise.Claim, gate *answerGate, inner *launchChecks, rt *fake.Runtime) {
	t.Helper()
	if view.Generation != c.Generation || view.Session != c.Session || !view.RunsNothing() {
		t.Fatalf("published state = %s, generation = %d, session = %q; want a stopped claim at generation %d with session %q",
			view.State, view.Generation, view.Session, c.Generation, c.Session)
	}
	if !slices.Equal(inner.checked, []uint64{c.Generation}) {
		t.Fatalf("store checked launches at generations %v, want one check at %d", inner.checked, c.Generation)
	}
	if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != 0 {
		t.Fatalf("the runtime started %d processes, want none", got)
	}
	if gate.Running(c.Token, c.Session) {
		t.Errorf("Running = true after the decision published %s at the checked generation, want false", view.State)
	}
	if got := gate.Released(c.Token, c.Session); got != view.ProjectReleased() {
		t.Errorf("Released = %t after the decision published %s, want %t", got, view.State, view.ProjectReleased())
	}
}

func TestTheGateReadsAFailedClaimWhenTheRelaunchSpendsItsBudget(t *testing.T) {
	t.Parallel()
	c := gateMachineClaim(supervise.StateReady)
	c.Locator = &runtime.Locator{Claim: c.Token, Incarnation: "dead-process"}
	c.DeathCharged = true
	c.Budgets.LaunchFailures = 1
	m, gate, inner, rt := newGateMachine(t, c, nil)

	if err := m.Handle(t.Context(), supervise.RecordedDeath{Claim: c.Token, Generation: c.Generation}); err != nil {
		t.Fatalf("relaunch the recorded death: %v", err)
	}
	view := m.View()
	if view.State != supervise.StateFailed || view.FailureCause != supervise.CauseDied || view.Budgets.LaunchFailures != 2 {
		t.Fatalf("relaunch left state %s, cause %q, and %d launch failures; want failed for a death with two launch failures",
			view.State, view.FailureCause, view.Budgets.LaunchFailures)
	}
	wantGateStopped(t, view, c, gate, inner, rt)
}

func TestTheGateReadsAQueuedClaimWhenItsParkedStartIsLeft(t *testing.T) {
	t.Parallel()
	c := gateMachineClaim(supervise.StateLaunching)
	c.Start = supervise.StartWork{Phase: phase.Testing, Generation: 1}
	m, gate, inner, rt := newGateMachine(t, c, func(d *supervise.Deps) {
		d.StepStands = func(context.Context, supervise.Claim, supervise.Delivery) (bool, error) {
			return false, nil
		}
	})
	if released, err := m.ReleaseUnfinishedLaunch(t.Context()); err != nil || !released {
		t.Fatalf("release the launch left unfinished at boot = %t, %v; want released", released, err)
	}

	err := m.Handle(t.Context(), supervise.RequestSpawn{Claim: c.Token, Unfinished: true})
	if !supervise.StartLeftAlone(err) {
		t.Fatalf("relaunch the unfinished start = %v, want only ErrStartLeft", err)
	}
	view := m.View()
	if view.State != supervise.StateQueued {
		t.Fatalf("the unfinished launch left state %s, want queued", view.State)
	}
	wantGateStopped(t, view, c, gate, inner, rt)
}
