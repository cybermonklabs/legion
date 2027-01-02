package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type lifecycleStore struct {
	*memStore
	operator   bool
	reserved   bool
	unanswered int
}

var errUnanswered = errors.New("the store did not answer the launch check")

func (s *lifecycleStore) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	if s.reserved {
		return Claim{}, treelifecycle.ErrCleanupReserved
	}
	c.OperatorTree = s.operator
	over, err := s.memStore.PutClaim(ctx, c)
	c.Over = over
	return c, err
}

func (s *lifecycleStore) CheckLaunch(_ context.Context, c Claim) error {
	if s.unanswered > 0 {
		s.unanswered--
		return errUnanswered
	}
	if s.reserved {
		return treelifecycle.ErrCleanupReserved
	}
	if c.OperatorTree != s.operator {
		return fmt.Errorf("the claim joined its tree under the other authority: %w", treelifecycle.ErrLifecycleClosed)
	}
	return nil
}

func lifecycleHarness(t *testing.T, store *lifecycleStore, c Claim) *harness {
	t.Helper()
	h := newBareHarness(t)
	store.memStore = h.store
	h.deps.Store = store
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func retiredClaim() Claim {
	c := queuedClaim()
	c.State, c.Session, c.SessionFile, c.Generation = StateQueued, "ses_kept", "/sessions/kept.jsonl", 3
	c.Budgets.LaunchFailures = 2
	return c
}

func TestARevivedClaimBindsTheTreesOpenLifecycleBeforeItLaunches(t *testing.T) {
	t.Parallel()
	store := &lifecycleStore{operator: true}
	h := lifecycleHarness(t, store, retiredClaim())
	h.must(RequestRetry{Claim: h.token})
	if got := h.m.Claim(); !got.OperatorTree || got.State != StateLaunching {
		t.Fatalf("revived claim = in the operator's tree %t, %s; want it bound to the operator's open tree and launching", got.OperatorTree, got.State)
	}
	if calls := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); calls != 1 {
		t.Fatalf("runtime starts = %d, want 1", calls)
	}
}

func TestARevivalDuringAReservedCleanupLaunchesNothingAndChargesNoBudget(t *testing.T) {
	t.Parallel()
	store := &lifecycleStore{reserved: true}
	h := lifecycleHarness(t, store, retiredClaim())
	if err := h.handle(RequestRetry{Claim: h.token}); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("retry during a reserved cleanup = %v, want the reservation's wait", err)
	}
	if calls := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); calls != 0 {
		t.Fatalf("runtime starts during a reserved cleanup = %d, want 0", calls)
	}
	stored := h.store.load(h.token)
	if stored.State != StateQueued || stored.Budgets.LaunchFailures != 2 {
		t.Fatalf("stored claim after the refused retry = %s, launch failures %d; want retired, 2",
			stored.State, stored.Budgets.LaunchFailures)
	}
}

func TestADeathDuringAReservedCleanupRelaunchesNothingAndChargesNoBudget(t *testing.T) {
	t.Parallel()
	store := &lifecycleStore{}
	h := lifecycleHarness(t, store, queuedClaim())
	h.reach(StateReady)
	store.reserved = true
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("death during a reserved cleanup = %v, want the reservation's wait", err)
	}
	h.wantCalls("Resume", 0)
	h.wantBudgets(Budgets{})
}

type reservingSuspend struct {
	*fake.Runtime
	store *lifecycleStore
}

func (r *reservingSuspend) Stop(ctx context.Context, loc runtime.Locator) error {
	r.store.reserved = true
	return r.Runtime.Stop(ctx, loc)
}

type unansweredSuspend struct {
	*fake.Runtime
	store  *lifecycleStore
	checks int
}

func (r *unansweredSuspend) Stop(ctx context.Context, loc runtime.Locator) error {
	r.store.unanswered = r.checks
	return r.Runtime.Stop(ctx, loc)
}

func TestARetirementWhoseRelaunchTheTreeLifecycleRefusesLeavesNoLiveClaimWithoutAProcess(t *testing.T) {
	t.Parallel()
	retirements := []struct {
		name          string
		reach, retire func(h *harness)
		state         ClaimState
		kept, retired Budgets
	}{
		{
			name:   "the registration deadline",
			reach:  func(h *harness) { h.reach(StateRegistered) },
			retire: func(h *harness) { h.advance(deadline) },
			state:  StateRegistered, kept: Budgets{}, retired: Budgets{},
		},
		{
			name: "a prompt retirement",
			reach: func(h *harness) {
				h.reach(StateReady)
				h.must(RequestDeliver{Claim: h.token, Task: "the task"})
				for range testLimits().PromptFailures - 1 {
					h.advance(testRPC)
					h.observe(runtime.Alive)
				}
			},
			retire: func(h *harness) { h.advance(testRPC) },
			state:  StateReady, kept: Budgets{PromptFailures: 2}, retired: Budgets{PromptRetires: 1},
		},
	}
	refusals := []struct {
		name    string
		refuse  func(h *harness, store *lifecycleStore)
		stopped bool
	}{
		{name: "its tree's cleanup already reserved", refuse: func(_ *harness, store *lifecycleStore) { store.reserved = true }},
		{
			name: "its tree's cleanup reserved while the stop waits out its grace",
			refuse: func(h *harness, store *lifecycleStore) {
				h.m.deps.Runtime = &reservingSuspend{Runtime: h.rt, store: store}
			},
			stopped: true,
		},
	}
	events := []struct {
		name  string
		event func(h *harness, store *lifecycleStore) Event
	}{
		{"the daemon's suspend", func(h *harness, _ *lifecycleStore) Event {
			return RequestEnd{Claim: h.token, Reason: "drain"}
		}},
		{"the root's exit", func(h *harness, _ *lifecycleStore) Event {
			return RequestExit{Claim: h.token, Generation: h.generation(), Session: session, Reason: "done"}
		}},
		{"a stale plugin found once launches are allowed again", func(h *harness, store *lifecycleStore) Event {
			store.reserved = false
			h.m.deps.PluginContract = 25
			return StalePlugin{Claim: h.token, Trigger: "sweep"}
		}},
	}
	for _, retirement := range retirements {
		for _, refusal := range refusals {
			for _, event := range events {
				t.Run(retirement.name+", "+refusal.name+": "+event.name, func(t *testing.T) {
					store := &lifecycleStore{}
					h := lifecycleHarness(t, store, rootClaim())
					retirement.reach(h)
					launched := h.locator()
					refusal.refuse(h, store)
					retirement.retire(h)
					if lines := h.logs.lines(errOutsideRow.Error()); len(lines) != 0 {
						t.Errorf("the retirement moved the claim outside its row's states: %v", lines)
					}
					left := h.claim()
					suspends := len(h.calls("Stop"))

					err := h.handleWithoutPanic(event.event(h, store))

					switch {
					case refusal.stopped:
						if left.State != StateQueued || left.Locator != nil || suspends != 1 || left.Budgets != retirement.retired {
							t.Errorf("the refusal after the stop left the claim %s with locator %+v, budgets %+v and %d stops; want queued with none, %+v and 1",
								left.State, left.Locator, left.Budgets, suspends, retirement.retired)
						}
					case left.State != retirement.state || left.Locator == nil || *left.Locator != launched || suspends != 0 || left.Budgets != retirement.kept:
						t.Errorf("the refusal before the stop left the claim %s with locator %+v, budgets %+v and %d suspensions; want %s on %+v, %+v and none",
							left.State, left.Locator, left.Budgets, suspends, retirement.state, launched, retirement.kept)
					}
					if err != nil {
						t.Errorf("%s: %v", event.name, err)
					}
					if c := h.claim(); c.Locator == nil && slices.Contains(live, c.State) {
						t.Errorf("after %s the claim is %s with no process", event.name, c.State)
					}
				})
			}
		}
	}
}

func TestARegistrationDeadlineTheTreeLifecycleRefusesIsTriedAgainAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	store := &lifecycleStore{}
	h := lifecycleHarness(t, store, queuedClaim())
	h.reach(StateRegistered)
	store.reserved = true
	h.advance(deadline)
	h.wantCalls("Stop", 0)
	h.wantState(StateRegistered)

	store.reserved = false
	h.advance(testProbe)

	h.wantCalls("Stop", 1)
	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestARetirementWhoseRelaunchTheStoreDoesNotCheckKeepsItsTaskAndRelaunchesAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		reach, retire    func(h *harness)
		left, relaunched Budgets
	}{
		{
			name: "the registration deadline",
			reach: func(h *harness) {
				h.reach(StateRegistered)
				h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing})
			},
			retire: func(h *harness) { h.advance(deadline) },
			left:   Budgets{}, relaunched: Budgets{LaunchFailures: 1},
		},
		{
			name: "a prompt retirement",
			reach: func(h *harness) {
				h.reach(StateReady)
				h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing})
				for range testLimits().PromptFailures - 1 {
					h.advance(testRPC)
					h.observe(runtime.Alive)
				}
			},
			retire: func(h *harness) { h.advance(testRPC) },
			left:   Budgets{PromptRetires: 1}, relaunched: Budgets{PromptRetires: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &lifecycleStore{}
			h := lifecycleHarness(t, store, queuedClaim())
			tc.reach(h)
			generation := h.generation()
			h.m.deps.Runtime = &unansweredSuspend{Runtime: h.rt, store: store, checks: 2}

			tc.retire(h)

			h.wantCalls("Stop", 1)
			h.wantCalls("Resume", 0)
			left := h.claim()
			if left.State != StateLaunching || left.Locator != nil || left.Generation != generation || left.Budgets != tc.left {
				t.Fatalf("the unchecked relaunch left the claim %s at generation %d with locator %+v and budgets %+v; want launching at %d with none and %+v",
					left.State, left.Generation, left.Locator, left.Budgets, generation, tc.left)
			}
			if p := left.Pending; p == nil || p.Task != "the task" || p.Phase != phase.Implementing {
				t.Fatalf("the unchecked relaunch left the pending task %+v, want the phase's task kept", p)
			}
			if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Locator != nil || stored.Pending == nil || stored.Pending.Phase != phase.Implementing {
				t.Fatalf("stored %s with locator %+v and pending %+v, want launching with no process and the phase's task", stored.State, stored.Locator, stored.Pending)
			}

			h.advance(testProbe)

			h.wantCalls("Resume", 0)
			if c := h.claim(); c.State != StateLaunching || c.Locator != nil || c.Budgets != tc.left {
				t.Fatalf("after a retry the store did not answer the claim is %s with locator %+v and budgets %+v; want launching with none and %+v",
					c.State, c.Locator, c.Budgets, tc.left)
			}
			h.must(StreamClosed{Claim: h.token})
			if lines := h.logs.lines("probed with no process to probe"); len(lines) != 1 {
				t.Errorf("logged %v, want the close's probe to find no process once", lines)
			}

			h.advance(testProbe)

			resumed := h.wantCalls("Resume", 1)[0]
			c := h.claim()
			if c.State != StateLaunching || c.Locator == nil || c.Generation != generation+1 || c.Budgets != tc.relaunched || resumed.Spec.ResumeSessionFile != sessionFile {
				t.Fatalf("after the checked retry the claim is %s at generation %d with locator %+v and budgets %+v, resuming %q; want the same session launching at %d with a process and %+v",
					c.State, c.Generation, c.Locator, c.Budgets, resumed.Spec.ResumeSessionFile, generation+1, tc.relaunched)
			}
			if lines := h.logs.lines("trying it again at the probe interval"); len(lines) != 2 {
				t.Errorf("logged %v, want each unchecked relaunch named once", lines)
			}
			h.relaunched()
			if prompts := h.prompts(); len(prompts) == 0 || !strings.Contains(prompts[len(prompts)-1].Message, "the task") {
				t.Errorf("the relaunched agent was prompted %+v, want the phase's task", prompts)
			}
		})
	}
}

type heldCheckStore struct {
	*memStore
	passes  int
	refusal error
}

func (s *heldCheckStore) CheckLaunch(context.Context, Claim) error {
	if s.passes > 0 {
		s.passes--
		return nil
	}
	return s.refusal
}

var errReleaseHolds = fmt.Errorf("launch %s: %w", testToken, wait.Routine(wait.New("the project release holds every start until the daemon's next boot")))

func TestARelaunchTheLaunchCheckRefusesWithAWaitLogsTheWaitOnceAtInfo(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	store := &heldCheckStore{memStore: h.store}
	h.m.deps.Store = store
	want := func(when string, waits, refusals []slog.Level) {
		t.Helper()
		if got := h.records.levels(relaunchWaitLine); !slices.Equal(got, waits) {
			t.Fatalf("%s, the wait's lines are at %v; want %v", when, got, waits)
		}
		if got := h.records.levels(relaunchRefusedLine); !slices.Equal(got, refusals) {
			t.Fatalf("%s, the refusal's lines are at %v; want %v", when, got, refusals)
		}
	}
	quiet := func(when string, from int) {
		t.Helper()
		for _, r := range h.records.since(from) {
			if r.level >= slog.LevelWarn || r.message == timerLine {
				t.Fatalf("%s, the log holds %q at %s; want nothing at Warn or above, and no timer's line, while the release holds the relaunch",
					when, r.message, r.level)
			}
		}
	}
	written := func() int {
		return len(h.records.since(0))
	}
	began := func() int {
		t.Helper()
		kept := h.records.since(0)
		for i := len(kept) - 1; i >= 0; i-- {
			if kept[i].message == relaunchWaitLine {
				return i
			}
		}
		t.Fatal("the log holds no line of the wait")
		return 0
	}
	info, debug, warn := slog.LevelInfo, slog.LevelDebug, slog.LevelWarn

	store.passes, store.refusal = 1, errReleaseHolds
	h.advance(deadline)
	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the relaunch the release refused left the claim %s with locator %+v, want launching with no process", c.State, c.Locator)
	}
	want("at the refusal that begins the wait", []slog.Level{info}, nil)
	quiet("from the refusal that begins the wait", began())

	from := written()
	h.advance(testProbe)
	h.advance(testProbe)
	h.wantCalls("Resume", 0)
	want("after two retries the release refused", []slog.Level{info, debug, debug}, nil)
	quiet("at two retries the release refused", from)

	store.refusal = errUnanswered
	h.advance(testProbe)
	want("after a retry the store did not answer", []slog.Level{info, debug, debug}, []slog.Level{warn})

	store.refusal = errReleaseHolds
	from = written()
	h.advance(testProbe)
	h.advance(testProbe)
	want("after two retries the release refused again", []slog.Level{info, debug, debug, info, debug}, []slog.Level{warn})
	quiet("at two retries the release refused again", from)

	store.refusal = nil
	h.advance(testProbe)
	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.connect()
	h.register()

	store.passes, store.refusal = 1, errReleaseHolds
	h.advance(deadline)
	h.wantCalls("Resume", 1)
	want("at the refusal of the relaunched process's own relaunch", []slog.Level{info, debug, debug, info, debug, info}, []slog.Level{warn})
	quiet("from the refusal of the relaunched process's own relaunch", began())
}

func TestARegistrationDeadlineTheReleaseHoldsLogsNothingAtWarnAtAnyRetry(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	h.m.deps.Store = &heldCheckStore{memStore: h.store, refusal: errReleaseHolds}
	from := len(h.records.since(0))

	h.advance(deadline)
	for range 3 {
		h.advance(testProbe)
	}

	h.wantCalls("Stop", 0)
	h.wantState(StateRegistered)
	debug := slog.LevelDebug
	if got := h.records.levels(timerLine); !slices.Equal(got, []slog.Level{debug, debug, debug, debug}) {
		t.Fatalf("the timer wrote its lines at %v, want 4 at Debug: one at the deadline and one at each of its three retries at the probe interval, the release's wait being routine", got)
	}
	for _, r := range h.records.of(timerLine) {
		if kind, _ := r.attr("timer"); kind.String() != string(TimerRegistration) {
			t.Fatalf("the timer wrote its line for the %q timer, want the registration deadline", kind)
		}
	}
	for _, r := range h.records.since(from) {
		if r.level >= slog.LevelWarn {
			t.Fatalf("the log holds %q at %s; want nothing at Warn or above while the release holds the deadline's retirement", r.message, r.level)
		}
	}
}

func TestARegistrationDeadlineWhoseCheckJoinsTheReleasesWaitToAFaultLogsTheTimerAtError(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	h.m.deps.Store = &heldCheckStore{memStore: h.store, refusal: errors.Join(errReleaseHolds, errUnanswered)}

	h.advance(deadline)
	h.advance(testProbe)

	h.wantCalls("Stop", 0)
	h.wantState(StateRegistered)
	if got := h.records.levels(timerLine); !slices.Equal(got, []slog.Level{slog.LevelError, slog.LevelError}) {
		t.Fatalf("the timer wrote its lines at %v, want 2 at Error: one at the deadline and one at its retry, the store's fault beside the release's wait", got)
	}
}

func TestARelaunchTheLaunchCheckRefusesWithAWaitThatIsNotRoutineIsLoggedAtWarn(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	refusal := fmt.Errorf("launch %s: %w", testToken, wait.New("the launch waits for something nobody marked routine"))
	h.m.deps.Store = &heldCheckStore{memStore: h.store, passes: 1, refusal: refusal}

	h.advance(deadline)
	h.advance(testProbe)

	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the refused relaunch left the claim %s with locator %+v, want launching with no process", c.State, c.Locator)
	}
	h.wantCalls("Resume", 0)
	if waits := h.records.of(relaunchWaitLine); len(waits) != 0 {
		t.Fatalf("the refusal wrote the routine wait's line %d times, want none: the wait is not routine", len(waits))
	}
	for line, want := range map[string]slog.Level{relaunchRefusedLine: slog.LevelWarn, timerLine: slog.LevelError} {
		if got := h.records.levels(line); !slices.Equal(got, []slog.Level{want, want}) {
			t.Fatalf("the log holds %q at %v, want it twice at %s: at the refusal and at its retry", line, got, want)
		}
	}
}

func TestARelaunchTheLaunchCheckRefusesWithTheReleasesWaitJoinedToAFaultIsLoggedAtWarnAndAnswered(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	h.m.deps.Store = &heldCheckStore{memStore: h.store, passes: 1, refusal: errors.Join(errReleaseHolds, errUnanswered)}

	h.advance(deadline)
	h.advance(testProbe)

	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the refused relaunch left the claim %s with locator %+v, want launching with no process", c.State, c.Locator)
	}
	h.wantCalls("Resume", 0)
	if waits := h.records.of(relaunchWaitLine); len(waits) != 0 {
		t.Fatalf("the refusal wrote the routine wait's line %d times, want none: a fault is joined to the wait", len(waits))
	}
	if got := h.records.levels(relaunchRefusedLine); !slices.Equal(got, []slog.Level{slog.LevelWarn, slog.LevelWarn}) {
		t.Fatalf("the log holds %q at %v, want it twice at %s: at the refusal and at its retry", relaunchRefusedLine, got, slog.LevelWarn)
	}
	timers := h.records.of(timerLine)
	if len(timers) != 2 {
		t.Fatalf("the timer wrote %d lines, want 2, one at the refusal and one at its retry: the decision answers the refusal's error", len(timers))
	}
	for _, r := range timers {
		answered, _ := r.attr("error")
		if r.level != slog.LevelError || !strings.Contains(answered.String(), errUnanswered.Error()) {
			t.Fatalf("the timer wrote its line at %s with error %q, want Error with the store's fault %q in the decision's answer",
				r.level, answered, errUnanswered)
		}
	}
}

func TestARetirementWhoseRelaunchTheStoreDoesNotWriteKeepsItsTaskAndRelaunchesAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing})
	retired := h.locator()
	h.m.deps.Runtime = &failingWritesSuspend{Runtime: h.rt, store: h.store}

	h.advance(deadline)

	c := h.claim()
	if c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the unwritten launch left the claim %s with locator %+v, want launching with no process", c.State, c.Locator)
	}
	if p := c.Pending; p == nil || p.Task != "the task" || p.Phase != phase.Implementing {
		t.Fatalf("the unwritten launch left the pending task %+v, want the phase's task kept", p)
	}
	if _, ok := h.m.timers[TimerRelaunch]; !ok {
		t.Fatalf("the unwritten launch armed %v, want the relaunch's retry", h.m.timers)
	}
	if stops := h.calls("Stop"); len(stops) != 2 || stops[0].Locator != retired || stops[1].Locator != retired {
		t.Errorf("stopped %+v, want the retired process stopped by the retirement and again by the launch that let it go", stops)
	}
	if lines := h.logs.lines("the launch could not be written; trying it again at the probe interval"); len(lines) != 1 {
		t.Errorf("logged %v, want the unwritten launch named once", lines)
	}
	h.wantCalls("Resume", 0)

	h.store.fail("PutClaim", nil)
	h.advance(testProbe)

	resumed := h.wantCalls("Resume", 1)[0]
	if c := h.claim(); c.State != StateLaunching || c.Locator == nil || resumed.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("after the retry the claim is %s with locator %+v, resuming %q; want the same session launching with a process", c.State, c.Locator, resumed.Spec.ResumeSessionFile)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Locator == nil || stored.Pending == nil || stored.Pending.Phase != phase.Implementing {
		t.Fatalf("stored %s with locator %+v and pending %+v, want the relaunch's process and the phase's task", stored.State, stored.Locator, stored.Pending)
	}
	h.relaunched()
	if prompts := h.prompts(); len(prompts) == 0 || !strings.Contains(prompts[len(prompts)-1].Message, "the task") {
		t.Errorf("the relaunched agent was prompted %+v, want the phase's task", prompts)
	}
}

type failingWritesSuspend struct {
	*fake.Runtime
	store *memStore
}

func (r *failingWritesSuspend) Stop(ctx context.Context, loc runtime.Locator) error {
	r.store.fail("PutClaim", errBoom)
	return r.Runtime.Stop(ctx, loc)
}

func TestWhatLetsAWaitingRelaunchsClaimGoDropsTheRelaunchWithItsTimer(t *testing.T) {
	t.Parallel()
	store := &lifecycleStore{}
	h := lifecycleHarness(t, store, queuedClaim())
	h.reach(StateRegistered)
	h.m.deps.Runtime = &unansweredSuspend{Runtime: h.rt, store: store, checks: 1}
	h.advance(deadline)
	if _, ok := h.m.timers[TimerRelaunch]; !ok || h.m.relaunch == nil {
		t.Fatalf("the unchecked relaunch armed %v with relaunch %t, want its retry waiting", h.m.timers, h.m.relaunch != nil)
	}

	h.must(RequestStop{Claim: h.token, By: AskedByOperator})

	h.wantState(StateQueued)
	if _, ok := h.m.timers[TimerRelaunch]; ok || h.m.relaunch != nil {
		t.Errorf("after the stop the timers are %v with relaunch %t, want the retry and its relaunch both gone", h.m.timers, h.m.relaunch != nil)
	}
}

func TestAPromptRetirementTheTreeLifecycleRefusesIsTriedAgainAtTheNextPromptFailure(t *testing.T) {
	t.Parallel()
	store := &lifecycleStore{}
	h := lifecycleHarness(t, store, queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing})
	for range testLimits().PromptFailures - 1 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	store.reserved = true
	h.advance(testRPC)
	h.wantCalls("Stop", 0)
	h.wantState(StateReady)
	h.wantBudgets(Budgets{PromptFailures: testLimits().PromptFailures - 1})

	store.reserved = false
	h.observe(runtime.Alive)
	h.advance(testRPC)

	h.wantCalls("Stop", 1)
	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{PromptRetires: 1})
	if p := h.claim().Pending; p == nil || p.Phase != phase.Implementing {
		t.Errorf("after the retirement the pending task is %+v, want the phase's task kept", p)
	}
}

func endedWhileHeld(t *testing.T) (*harness, *heldCheckStore, int) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	store := &heldCheckStore{memStore: h.store, refusal: errReleaseHolds}
	h.m.deps.Store = store
	starts := h.starts(h.token)
	h.observe(runtime.Gone)
	c := h.claim()
	if c.State != StateLaunching || c.Locator == nil || !c.DeathCharged || c.ProcessEndedAt().IsZero() || !h.armed(TimerRelaunch) {
		t.Fatalf("the death the launch check held left the claim %s with locator %+v, DeathCharged %v, process end %v and the relaunch timer armed %v; "+
			"want it starting over its ended process with its relaunch waiting on the check",
			c.State, c.Locator, c.DeathCharged, c.ProcessEndedAt(), h.armed(TimerRelaunch))
	}
	h.advance(testProbe)
	h.wantStarts(h.token, starts)
	return h, store, starts
}

func TestARelaunchTheLaunchCheckHoldsAfterTheProcessEndedWaitsAndGoesOnceWhenTheTriesGoOn(t *testing.T) {
	t.Parallel()
	h, store, starts := endedWhileHeld(t)
	ended := h.claim().Generation

	store.refusal = nil
	h.must(TriesGoOn{Claim: h.token})

	h.wantStarts(h.token, starts+1)
	if c := h.claim(); c.Generation <= ended || h.armed(TimerRelaunch) {
		t.Fatalf("the claim is at generation %d with the relaunch timer armed %v, want a generation past %d and no relaunch left waiting",
			c.Generation, h.armed(TimerRelaunch), ended)
	}
	h.advance(testProbe)
	h.must(TriesGoOn{Claim: h.token})
	h.wantStarts(h.token, starts+1)
}

func TestTheTriesGoingOnStartNothingWhileTheLaunchCheckStillHolds(t *testing.T) {
	t.Parallel()
	h, _, starts := endedWhileHeld(t)

	if err := h.handle(TriesGoOn{Claim: h.token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("the tries going on under a launch check that still holds returned %v, want nothing or the check's wait", err)
	}

	h.wantStarts(h.token, starts)
	if c := h.claim(); c.State != StateLaunching || !h.armed(TimerRelaunch) {
		t.Fatalf("the claim is %s with the relaunch timer armed %v, want its relaunch still waiting on the check", c.State, h.armed(TimerRelaunch))
	}
}

func TestAProcessStartRefusedAfterTheTriesGoOnIsTriedAgain(t *testing.T) {
	t.Parallel()
	h, store, starts := endedWhileHeld(t)
	store.refusal = nil
	holding, asked := true, 0
	h.m.deps.CheckProcessStart = func(context.Context, Claim) error {
		asked++
		if holding {
			return errReleaseHolds
		}
		return nil
	}

	if err := h.handle(TriesGoOn{Claim: h.token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("the tries going on returned %v, want nothing or the process start check's wait", err)
	}
	h.advance(testProbe)
	h.wantStarts(h.token, starts)
	if asked == 0 {
		t.Fatal("the process start check was never asked")
	}
	holding = false
	if !h.m.RetryWaitingLaunch() {
		t.Fatal("no launch waits after the refused process start, want the relaunch kept for the admission that lets it go")
	}
	waitForLines(t, h, func() bool { return h.starts(h.token) > starts })
	h.settle(h.m)

	h.wantStarts(h.token, starts+1)
	h.advance(testProbe)
	h.wantStarts(h.token, starts+1)
}

func TestTheTriesGoingOnLeaveARunningClaimAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	starts, generation := h.starts(h.token), h.claim().Generation

	h.must(TriesGoOn{Claim: h.token})

	h.wantStarts(h.token, starts)
	h.wantState(StateReady)
	if got := h.claim().Generation; got != generation {
		t.Fatalf("the tries going on moved a running claim from generation %d to %d", generation, got)
	}
}

func TestARetryOfAnAgentWhoseProcessEndedUnderTheLaunchCheckRelaunchesItOnce(t *testing.T) {
	t.Parallel()
	h, store, starts := endedWhileHeld(t)
	store.refusal = nil

	h.must(RequestAskedRetry{Claim: h.token, By: AskedByController})

	h.wantStarts(h.token, starts+1)
	if h.armed(TimerRelaunch) {
		t.Fatal("the retry left the relaunch timer armed, want the relaunch taken")
	}
	h.advance(testProbe)
	h.wantStarts(h.token, starts+1)
}

func TestARetryOfARunningAgentIsStillRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	starts := h.starts(h.token)

	err := h.handle(RequestAskedRetry{Claim: h.token, By: AskedByController})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Reason != "the claim has not failed" {
		t.Fatalf("the retry of a running agent returned %v, want the refusal that the claim has not failed", err)
	}
	h.wantStarts(h.token, starts)
}

func TestAStopEndsTheRelaunchThatWaitsOnTheLaunchCheck(t *testing.T) {
	t.Parallel()
	h, store, starts := endedWhileHeld(t)

	h.must(RequestStop{Claim: h.token, By: AskedByOperator})

	h.wantState(StateQueued)
	if h.armed(TimerRelaunch) {
		t.Fatal("the stop left the relaunch timer armed, want the waiting relaunch ended")
	}
	store.refusal = nil
	h.must(TriesGoOn{Claim: h.token})
	h.advance(testProbe)
	h.advance(testProbe)
	h.wantStarts(h.token, starts)
	h.wantState(StateQueued)
}
