package supervise

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// epochStore is the in-memory store over one tree lifecycle: AdmitClaim binds the open epoch or
// refuses a reserved cleanup, and CheckLaunch refuses a reserved or stale epoch, as the Postgres
// store does through the shared serializer. It fails the next unanswered launch checks first, as a
// store that does not answer fails them.
type epochStore struct {
	*memStore
	epoch      uint64
	reserved   bool
	unanswered int
	// admissions counts the admissions the store was asked for, landed or refused.
	admissions int
}

// errUnanswered is a launch check the store did not answer: no lifecycle refused it.
var errUnanswered = errors.New("the store did not answer the launch check")

func (s *epochStore) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	s.admissions++
	if s.reserved {
		return Claim{}, treelifecycle.ErrCleanupReserved
	}
	c.TreeEpoch = s.epoch
	over, err := s.memStore.PutClaim(ctx, c)
	if err != nil {
		return Claim{}, err
	}
	c.Over, c.MessageMarkAt = over, s.memStore.load(c.Token).MessageMarkAt
	return c, nil
}

func (s *epochStore) CheckLaunch(_ context.Context, c Claim) error {
	if s.unanswered > 0 {
		s.unanswered--
		return errUnanswered
	}
	if s.reserved {
		return treelifecycle.ErrCleanupReserved
	}
	if c.TreeEpoch != s.epoch {
		return fmt.Errorf("bound epoch %d is stale; current is %d: %w", c.TreeEpoch, s.epoch, treelifecycle.ErrEpochStale)
	}
	return nil
}

func lifecycleHarness(t *testing.T, store *epochStore, c Claim) *harness {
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

func retiredOfEpoch(epoch uint64) Claim {
	c := queuedClaim()
	c.State, c.TreeEpoch, c.Session, c.SessionFile, c.Generation = StateQueued, epoch, "ses_kept", "/sessions/kept.jsonl", 3
	c.Budgets.LaunchFailures = 2
	return c
}

// A retired claim brought back after its tree's cleanup confirmed and a fresh root admission
// opened the next epoch binds that epoch before it launches; a machine that kept the retired
// claim's epoch would be refused as stale and the re-admitted tree's role would never start.
func TestARevivedClaimBindsTheTreesOpenEpochBeforeItLaunches(t *testing.T) {
	t.Parallel()
	store := &epochStore{epoch: 2}
	h := lifecycleHarness(t, store, retiredOfEpoch(1))
	h.must(RequestRetry{Claim: h.token})
	if got := h.m.Claim(); got.TreeEpoch != 2 || got.State != StateLaunching {
		t.Fatalf("revived claim = epoch %d in %s, want epoch 2 launching", got.TreeEpoch, got.State)
	}
	if calls := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); calls != 1 {
		t.Fatalf("runtime starts = %d, want 1", calls)
	}
}

// While the tree's cleanup is reserved, a revival is the named wait: nothing launches, the claim
// keeps its state, and its stored launch-failure budget is not charged, so the start retries.
func TestARevivalDuringAReservedCleanupLaunchesNothingAndChargesNoBudget(t *testing.T) {
	t.Parallel()
	store := &epochStore{epoch: 1, reserved: true}
	h := lifecycleHarness(t, store, retiredOfEpoch(1))
	if err := h.handle(RequestRetry{Claim: h.token}); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("retry during a reserved cleanup = %v, want the reservation's wait", err)
	}
	if calls := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); calls != 0 {
		t.Fatalf("runtime starts during a reserved cleanup = %d, want 0", calls)
	}
	stored := h.store.load(h.token)
	if stored.State != StateQueued || stored.Budgets.LaunchFailures != 2 || stored.TreeEpoch != 1 {
		t.Fatalf("stored claim after the refused retry = %s, launch failures %d, epoch %d; want retired, 2, epoch 1",
			stored.State, stored.Budgets.LaunchFailures, stored.TreeEpoch)
	}
}

// A process that dies while its tree's cleanup is reserved is not relaunched, and the refused
// relaunch charges no launch failure: the close retires the claim, and a budget spent here would
// follow the claim into its tree's next run.
func TestADeathDuringAReservedCleanupRelaunchesNothingAndChargesNoBudget(t *testing.T) {
	t.Parallel()
	store := &epochStore{epoch: 1}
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

// reservingSuspend reserves its tree's cleanup while a stop waits out its grace: after a
// retirement's own lifecycle check, and before its relaunch's.
type reservingSuspend struct {
	*fake.Runtime
	store *epochStore
}

func (r *reservingSuspend) Stop(ctx context.Context, loc runtime.Locator) error {
	r.store.reserved = true
	return r.Runtime.Stop(ctx, loc)
}

// unansweredSuspend has its store fail the next checks launch checks once a stop lands: after a
// retirement's own lifecycle check, and before its relaunch's.
type unansweredSuspend struct {
	*fake.Runtime
	store  *epochStore
	checks int
}

func (r *unansweredSuspend) Stop(ctx context.Context, loc runtime.Locator) error {
	r.store.unanswered = r.checks
	return r.Runtime.Stop(ctx, loc)
}

// refuseLate is the agent answering its acknowledged prompt a failure with no turn of its own
// running, which charges the prompt (lateRefused).
func refuseLate(h *harness) error {
	h.t.Helper()
	return h.handle(StreamLateRefusal{Claim: h.token, DeliveryID: h.pending().ID, Error: "No API key found for anthropic."})
}

// A retirement whose relaunch the tree lifecycle refuses — the registration deadline's, or a prompt
// retirement's, whichever of the prompt's outcomes reached the limit: a turn that never started, a
// refusal of the prompt, or a late refusal of it — never leaves a live claim with no process for the
// rows that act on one. A lifecycle that already refuses retires nothing: the claim keeps its process
// and is charged nothing more. One that begins to refuse while the stop waits out its grace refuses
// a relaunch whose process is gone: the claim is left suspended by the daemon, running nothing.
// Either way the daemon's suspend, the root's exit, and a stale plugin found once launches are
// allowed again are handled as on any claim in that state.
func TestARetirementWhoseRelaunchTheTreeLifecycleRefusesLeavesNoLiveClaimWithoutAProcess(t *testing.T) {
	t.Parallel()
	retirements := []struct {
		name string
		// reach brings the claim to the moment its retirement is decided, and retire decides it.
		reach, retire func(h *harness)
		// state and kept are the claim a refusal before the retirement leaves, its process kept;
		// retired is the budgets of one whose relaunch was refused after the stop.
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
		{
			name: "a refused prompt's retirement",
			reach: func(h *harness) {
				h.reach(StateReady)
				h.conn.RefusePrompt("the model provider refused the request")
				h.must(RequestDeliver{Claim: h.token, Task: "the task"})
				h.observe(runtime.Alive)
			},
			retire: func(h *harness) { h.observe(runtime.Alive) },
			state:  StateReady, kept: Budgets{PromptFailures: 2}, retired: Budgets{PromptRetires: 1},
		},
		{
			name: "a late refusal's retirement",
			reach: func(h *harness) {
				h.reach(StateReady)
				h.must(RequestDeliver{Claim: h.token, Task: "the task"})
				for range testLimits().PromptFailures - 1 {
					if err := refuseLate(h); err != nil {
						h.t.Fatalf("refuse the acknowledged prompt: %v", err)
					}
					h.observe(runtime.Alive)
				}
			},
			retire: func(h *harness) {
				if err := refuseLate(h); errors.Is(err, errOutsideRow) {
					h.t.Errorf("the late refusal's retirement: %v", err)
				}
			},
			state: StateReady, kept: Budgets{PromptFailures: 2}, retired: Budgets{PromptRetires: 1},
		},
	}
	refusals := []struct {
		name   string
		refuse func(h *harness, store *epochStore)
		// stopped is whether the retirement stopped the process before its relaunch was refused.
		stopped bool
	}{
		{name: "its tree's cleanup already reserved", refuse: func(_ *harness, store *epochStore) { store.reserved = true }},
		{
			name:    "its tree's cleanup reserved while the stop waits out its grace",
			refuse:  func(h *harness, store *epochStore) { h.m.deps.Runtime = &reservingSuspend{Runtime: h.rt, store: store} },
			stopped: true,
		},
	}
	events := []struct {
		name  string
		event func(h *harness, store *epochStore) Event
	}{
		{"the daemon's suspend", func(h *harness, _ *epochStore) Event {
			return RequestEnd{Claim: h.token, Reason: "drain"}
		}},
		{"the root's exit", func(h *harness, _ *epochStore) Event {
			return RequestExit{Claim: h.token, Generation: h.generation(), Session: session, Reason: "done"}
		}},
		{"a stale plugin found once launches are allowed again", func(h *harness, store *epochStore) Event {
			store.reserved = false
			h.m.deps.PluginContract = 25
			return StalePlugin{Claim: h.token, Trigger: "sweep"}
		}},
	}
	for _, retirement := range retirements {
		for _, refusal := range refusals {
			for _, event := range events {
				t.Run(retirement.name+", "+refusal.name+": "+event.name, func(t *testing.T) {
					store := &epochStore{epoch: 1}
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

// A registration deadline whose relaunch the tree lifecycle refuses is tried again at the probe
// interval, as one whose stop fails is: once launches are allowed again, the next try retires the
// process and relaunches the same session.
func TestARegistrationDeadlineTheTreeLifecycleRefusesIsTriedAgainAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	store := &epochStore{epoch: 1}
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

// A retirement whose relaunch the store does not check once the stop has landed — its Postgres did
// not answer — keeps the claim's task and relaunches the same session once the store answers: no
// tree is closing, so nothing else would retire or resume the claim. The claim is left launching with
// no process, its phase's task kept, and the relaunch is tried again at each probe interval until the
// check passes; a registration deadline's relaunch is charged its launch failure then, a prompt
// retirement's is not. The relaunched agent is handed the task once it is ready.
func TestARetirementWhoseRelaunchTheStoreDoesNotCheckKeepsItsTaskAndRelaunchesAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		reach, retire func(h *harness)
		// left is the budgets the unchecked relaunch leaves, relaunched the budgets once it runs.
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
			store := &epochStore{epoch: 1}
			h := lifecycleHarness(t, store, queuedClaim())
			tc.reach(h)
			generation := h.generation()
			// The store answers neither the relaunch's own check nor its first retry.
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
			// The retired process's connection closes meanwhile: there is nothing to probe, and the
			// relaunch still waits for its timer.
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

// heldCheckStore is the in-memory store whose launch check lets the next passes checks through
// and answers refusal to every one after them, nil for none: a routine wait, as the daemon's
// launch check answers while the project release holds every start (errReleaseHolds), a wait that
// is not routine, or a store that did not answer (errUnanswered).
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

// errReleaseHolds is the launch check's refusal while the project release holds every start, as
// the daemon's launch check answers it (internal/daemon's launchGatedStore, errProjectReleased):
// a routine wait (wait.Routine), wrapped with the launch it refused.
var errReleaseHolds = fmt.Errorf("launch %s: %w", testToken, wait.Routine(wait.New("the project release holds every start until the daemon's next boot")))

// A relaunch the launch check refuses with a routine wait, as it refuses every relaunch while the
// project release holds every start, is logged at Info at the refusal that begins the wait and at
// Debug at each probe interval's retry it refuses after that, and nothing of the wait is logged at
// Warn or above: the release holds for up to its bound, and the operator who released the project
// asked for that. That holds for the timer that retries it too (timerLine, fire): the wait is
// answered to no caller, so the timer writes no line for it. A refusal that is no routine
// wait, a store that did not answer, is still logged at Warn at each retry, its timer's line at
// Error, and it ends the wait, so the next wait logs at Info again; so do a launch check that
// passes (launchAfter) and a let-go of the claim's process (letGo), here the check of the retry
// that starts the process again and the retirement of that process.
//
// The negative controls are relaunchRefused logging every refusal at Warn, a wait's included:
// the refusal that begins the wait then writes no line at Info; and relaunchRefused answering the
// wait with its error: the timer then writes its line at the refusal that begins the wait and at
// each retry the release refuses.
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
	// quiet fails where a record from the from'th on is at Warn or above, or is the timer's line
	// (timerLine), which fire writes only for a decision that answered an error, at Debug where
	// that error holds nothing but routine waits (DecisionErrorLevel).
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

	// The registration deadline's own check passes, and the release holds every start by the time
	// its stop has landed, so the relaunch's check is refused.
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

// A registration deadline whose own launch check the project release refuses keeps the process,
// retires nothing, and tries the deadline again at each probe interval for as long as the release
// holds (registrationDeadline), answering the release's routine wait to the timer that fired it
// every time. The timer logs that wait at Debug (fire, DecisionErrorLevel), so nothing of the wait
// is logged at Warn or above, at the deadline or at any of its retries: the operator who released
// the project asked for it, and a line at Error every probe interval for each such claim would
// send whoever reads the log to look at nothing.
//
// The negative control is fire logging every decision's error at Error: the
// deadline and each of its retries then write the timer's line at Error.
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

// A registration deadline whose launch check answers the release's routine wait joined to a fault,
// a store that did not answer beside it, is logged as the fault: the timer writes its line at
// Error at the deadline and at its retry (fire, DecisionErrorLevel). A decision's error joins
// whatever the decision met (handle joins the row's answer with settle's and the row-move
// check's), so the mark of a routine wait somewhere in it says nothing of the rest; only an error
// made of nothing but routine waits is kept at Debug (wait.OnlyRoutine). A store outage during a
// release would otherwise write no line at Error at all, the deadline meeting the release's wait
// at every probe interval.
//
// The negative control is DecisionErrorLevel keeping at Debug any error whose chain holds the mark
// anywhere: the timer then writes its lines at Debug.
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

// A relaunch the launch check refuses with a wait that is not routine, one the daemon never marked
// as nothing to act on (wait.Routine), is logged as every refusal that is no routine wait is: at
// Warn at each retry (relaunchRefusedLine), never on the release's quiet line, and answered with
// its error, which the timer that retries it logs at Error.
//
// The negative control is relaunchRefused telling the quiet wait from the rest by
// errors.Is(err, wait.ErrWaiting): this refusal then writes the wait's line at
// Info and Debug, and nothing at Warn.
func TestARelaunchTheLaunchCheckRefusesWithAWaitThatIsNotRoutineIsLoggedAtWarn(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	refusal := fmt.Errorf("launch %s: %w", testToken, wait.New("the launch waits for something nobody marked routine"))
	h.m.deps.Store = &heldCheckStore{memStore: h.store, passes: 1, refusal: refusal}

	// The registration deadline's own check passes, and its relaunch's check is refused, as is
	// the retry at the probe interval.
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

// A relaunch the launch check refuses with the release's routine wait joined to a fault, a store
// that did not answer beside it, is logged as the fault: at Warn at each retry
// (relaunchRefusedLine), never on the release's quiet line, and answered with its error, the fault
// in it, which the timer that retries it logs at Error. Only a refusal made of nothing but routine
// waits is the quiet wait (wait.OnlyRoutine), so a store that does not answer while a release
// holds is not dropped from the decision's answer.
//
// The negative control is relaunchRefused taking the quiet branch wherever the mark is in the
// chain: the refusal then writes the wait's line at Info and Debug and nothing
// at Warn, and the decision answers only the claim's write, so the timer writes no line and the
// store's fault is answered to nobody.
func TestARelaunchTheLaunchCheckRefusesWithTheReleasesWaitJoinedToAFaultIsLoggedAtWarnAndAnswered(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	h.m.deps.Store = &heldCheckStore{memStore: h.store, passes: 1, refusal: errors.Join(errReleaseHolds, errUnanswered)}

	// The registration deadline's own check passes, and its relaunch's check is refused, as is
	// the retry at the probe interval.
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

// refusingAdmit is an epochStore whose admission the tree lifecycle refuses with err, its launch
// check answering as the store's does: the tree closed again, or its cleanup was reserved, between
// the stale check of a waiting launch and its admission at the open epoch.
type refusingAdmit struct {
	*epochStore
	err error
}

func (s *refusingAdmit) AdmitClaim(context.Context, Claim) (Claim, error) {
	s.admissions++
	return Claim{}, s.err
}

// reopenedRun is the generation of the run the tree reopened at in
// TestAWaitingRelaunchTheTreeReopenedUnderLaunchesForTheReopenedRunsTask, closedRun the one before.
const reopenedRun, closedRun = 2, 1

// A retirement's relaunch whose check the store did not answer waits with no process, bound to the
// tree's epoch 1, holding the task of the run it worked, and the tree closes and reopens at epoch 2
// meanwhile, so the relaunch's next check finds its epoch stale. Where a start of the reopened run
// then reached the waiting claim and left it that run's task (deliverLater), the claim is
// admitted at the open epoch for that task and launched once, for the task's own agent, the task
// kept for that agent: the start that left it is spent, and nothing else would bring the claim
// back. The task may be of a phase of the reopened run or of no phase: a retro after the close,
// whose start reopened the lifecycle, a retro's wake, a production check look, or a root
// architect's task of the tree's run, the run its architect runs on, while the root has an
// architect to hear it (Deps.RootRunHears, which internal/daemon's
// TestRootRunHearsReadsTheTreesRootOnce holds to one read of the record across a root's next
// change and a re-admission between two reads). Where the task is another agent's than the one
// whose session the claim holds, the launch leaves that session and starts the task's agent in a
// session of its own, as the reopened run's own start would have; and where that leave waits
// for the Envoy listener to free the claim's role, the relaunch waits for it at the probe interval
// and launches once it is freed. The run before is over for the claim, so the admission starts its
// budgets afresh, as the retry a start of a queued claim makes does: the prompt retirement that
// failed its launch counts against nothing, and the next one does not fail the claim. The
// admission's write ends the row's message mark, and memory takes the row's.
//
// A claim holding no task, one of the closed run's work, which the issue's record no longer holds,
// a retro that has ended, a root architect's task of the run before, or an operator's own task,
// which no fence of a run judges, has its session ended and is left queued with no launch, no
// retry and no admission asked; a task of no phase is kept for the next start. So does one whose
// admission at the open epoch an answer refuses — the tree closed again, also where a refused
// claim write opened the window after it while the launch waited, since the waiting relaunch runs
// at the window's end, outside it; or its cleanup reserved between the stale check and the
// admission, which is a wait to an ordinary start but here the tree's refusal, whose close retires
// the claim. Each ended claim's message mark ends with its session in memory and in the store
// alike.
//
// The negative controls are the stale epoch ended as every other tree refusal is (relaunchRefused
// asking no task of the open epoch), which leaves every launching row queued; openRunTask asking
// the record nothing (its pendingWorkHolds check), which admits the claim holding the closed run's
// task, whose start's judge then refuses it, so the count of admissions tells the two apart; the
// task's agent dropped from the work of a task of no phase, which resumes the other agent's
// session; the waiting relaunch the rebuild arms moved inside the window, under which the
// refused admission of the window row leaves the mark in memory that the row's write ended; and a
// reserved cleanup taken for a wait (admitForOpenRun reading wait.ErrWaiting), under which the
// reserved row waits launching with its retry armed.
func TestAWaitingRelaunchTheTreeReopenedUnderLaunchesForTheReopenedRunsTask(t *testing.T) {
	t.Parallel()
	worked := RequestDeliver{ID: "outbox:41", Row: 41, Task: "implement before the close", Phase: phase.Implementing, Generation: closedRun}
	reopenedTask := RequestDeliver{ID: "outbox:61", Row: 61, Task: "implement the re-admitted issue", Phase: phase.Implementing, Generation: reopenedRun}
	retro := RequestDeliver{ID: "outbox:62", Row: 62, Task: "Continue Closed. Issue: LEGION-209. Phase: retro.", Generation: reopenedRun, RetroRun: 1}
	agentsRetro := retro
	agentsRetro.Agent = "agent-b"
	wake := RequestDeliver{ID: RetroWakeTaskID("outbox:63"), Row: 63, Task: "a retro ran in the tree within the last hour"}
	look := RequestDeliver{ID: "outbox:64", Row: 64, Task: "look at the production check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch}, LookID: "look-1"}
	rootsTask := RequestDeliver{ID: "outbox:65", Row: 65, Task: "the decisions of the re-admitted tree", Generation: reopenedRun}
	rootsEarlierTask := rootsTask
	rootsEarlierTask.ID, rootsEarlierTask.Row, rootsEarlierTask.Generation = "outbox:45", 45, closedRun
	operators := RequestDeliver{ID: "outbox:43", Row: 43, Task: "look at the flaky test first"}
	keyed := func() Claim {
		c := queuedClaim()
		c.SessionAgent = "agent-a"
		return c
	}
	for _, tc := range []struct {
		name  string
		claim func() Claim
		// task is the task the reopened run's start leaves on the waiting claim, delivered once
		// the tree has reopened; nil delivers none, and the claim holds the task it worked.
		task *RequestDeliver
		// retired retires the task the claim worked while the launch waits, so it holds none.
		retired bool
		// retroEnded is whether the retro of the delivered task has ended.
		retroEnded bool
		// launches is whether the stale relaunch launches the claim, fresh whether it starts the
		// task's agent in a session of its own, and agent the agent the claim's session is then of.
		launches, fresh bool
		agent           string
		// budget runs one more prompt retirement after the launch.
		budget bool
		// refusal is the tree lifecycle's refusal of the admission at the open epoch, nil for none;
		// window is whether a refused claim write opens the window after it while the launch
		// waits, and roleHeld whether the Envoy listener names the session the claim leaves as its
		// role's holder until the next probe.
		refusal          error
		window, roleHeld bool
		// kept is whether the ended claim keeps the task of no phase it holds.
		kept bool
	}{
		{name: "a start of the reopened run left its task on the claim", task: &reopenedTask, launches: true, budget: true},
		{name: "a retro after the close left its task, which names no phase", task: &retro, launches: true},
		{name: "a retro after the close left another agent's task", claim: keyed, task: &agentsRetro, launches: true, fresh: true, agent: "agent-b"},
		{name: "a retro after the close left another agent's task while the listener names the session as its role's", claim: keyed, task: &agentsRetro,
			launches: true, fresh: true, agent: "agent-b", roleHeld: true},
		{name: "a retro's wake reached the root's architect", claim: rootClaim, task: &wake, launches: true},
		{name: "a production check look was left on the claim", task: &look, launches: true},
		{name: "the root's architect holds its task of the tree's run", claim: rootClaim, task: &rootsTask, launches: true},
		{name: "the control: the claim holds no task", retired: true},
		{name: "the control: the claim holds only a task of the closed run's work"},
		{name: "the control: the claim holds a retro task whose retro has ended", task: &retro, retroEnded: true, kept: true},
		{name: "the control: the root's architect holds its task of the run before", claim: rootClaim, task: &rootsEarlierTask, kept: true},
		{name: "the control: the claim holds an operator's own task, of no run", task: &operators, kept: true},
		{name: "the control: the tree closed again and refuses the admission", task: &reopenedTask, refusal: treelifecycle.ErrLifecycleClosed},
		{name: "the control: the tree closed again and refuses the admission, a refused write's window open meanwhile", task: &reopenedTask,
			refusal: treelifecycle.ErrLifecycleClosed, window: true},
		{name: "the control: the tree's cleanup was reserved between the stale check and the admission", task: &reopenedTask,
			refusal: treelifecycle.ErrCleanupReserved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claimOf := queuedClaim
			if tc.claim != nil {
				claimOf = tc.claim
			}
			store := &epochStore{epoch: 1}
			h := lifecycleHarness(t, store, claimOf())
			// The issue's record holds the run that reopened and no step of the closed one; before
			// the close it holds the task the claim worked. Every other fence holds but the retro's
			// where the row's retro has ended.
			reopened := false
			h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				return !reopened || d.Phase == "" || d.Generation == reopenedRun, nil
			}
			h.m.deps.RetroAfterCloseHolds = func(context.Context, string, RetroRun) (bool, error) { return !tc.retroEnded, nil }
			h.m.deps.RetroWakeHolds = func(context.Context, string) (bool, error) { return true, nil }
			h.m.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) { return true, nil }
			h.m.deps.RootHears = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
			// The tree's run, which its root's architect runs on and a root architect's task is
			// stamped with (claim.StartGeneration), with a root that hears.
			h.m.deps.RootRunHears = func(_ context.Context, c Claim, d Delivery) (bool, error) {
				return d.Generation == claim.StartGeneration(claim.RoleArchitect, c.Tree, c.Tree, reopenedRun, reopenedRun), nil
			}
			roleHeld := tc.roleHeld
			h.m.deps.RoleHolder = func(context.Context, string) (string, string, error) {
				if roleHeld {
					return session, "live", nil
				}
				return "", "", nil
			}
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, ID: worked.ID, Row: worked.Row, Task: worked.Task, Phase: worked.Phase, Generation: worked.Generation})
			// The prompt retirement that ends this launch spends an attempt of the prompt budget,
			// keeps the task to send again, and its relaunch is the one the store does not check.
			for range testLimits().PromptFailures - 1 {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.m.deps.Runtime = &unansweredSuspend{Runtime: h.rt, store: store, checks: 1}
			h.advance(testRPC)
			spent := Budgets{PromptRetires: 1}
			if c := h.claim(); c.State != StateLaunching || c.Locator != nil || c.TreeEpoch != 1 || c.Budgets != spent {
				t.Fatalf("the unchecked relaunch left the claim %s with locator %+v at epoch %d and budgets %+v; want launching with none at epoch 1 and %+v",
					c.State, c.Locator, c.TreeEpoch, c.Budgets, spent)
			}
			if c := h.claim(); c.Pending == nil || c.Pending.ID != worked.ID {
				t.Fatalf("the waiting claim holds %+v, want the task %s kept for its next launch", c.Pending, worked.ID)
			}
			if tc.retired {
				if ok, err := h.m.RetireStoppedTask(h.ctx, worked.Phase, worked.Generation, 0); !ok || err != nil {
					t.Fatalf("retiring the task while the launch waits = %t, %v; want it retired", ok, err)
				}
			}
			marked := h.clock.Now()
			h.markMessage(h.m, marked)
			if c := h.claim(); !c.MessageMarked() || !h.store.load(h.token).MessageMarkAt.Equal(marked) {
				t.Fatalf("the waiting claim is marked %s in memory and %s in the store, want the message's mark in both",
					c.MessageMarkAt, h.store.load(h.token).MessageMarkAt)
			}
			if tc.roleHeld {
				// The store's hold of the session's id moves to another claim, as a rollback
				// leaves it, and the machine's memory of its hold goes with it.
				h.store.mu.Lock()
				h.store.holds[Hold{Kind: HoldSessionID, Name: session}] = "legion-other-claim"
				h.store.mu.Unlock()
				h.m.mu.Lock()
				h.m.heldNames = nil
				h.m.mu.Unlock()
			}

			store.epoch, reopened = 2, true
			if tc.task != nil {
				task := *tc.task
				task.Claim = h.token
				h.must(task)
			}
			if tc.refusal != nil {
				h.m.deps.Store = &refusingAdmit{epochStore: store, err: tc.refusal}
			}
			if tc.window {
				// The store refuses the retirement of the task the launch waits for, so the row
				// read again builds the machine anew and opens the window.
				h.store.fail("RetireDelivery", checkRefusal())
				if _, err := h.m.RetireStoppedTask(h.ctx, tc.task.Phase, tc.task.Generation, 0); err == nil {
					t.Fatal("the write that opens the window answered nil, want the store's refusal")
				}
				h.store.fail("RetireDelivery", nil)
				h.settle(h.m)
				if _, waits := h.m.writesWait(); !waits {
					t.Fatal("control: the refused write opened no window, so this row proves nothing of it")
				}
				if c := h.claim(); c.Pending == nil || c.Pending.ID != tc.task.ID || c.State != StateLaunching {
					t.Fatalf("the refused retirement left the claim %s holding %+v, want it launching with the task %s", c.State, c.Pending, tc.task.ID)
				}
			}
			resumed, spawned, admissions := len(h.calls("Resume")), len(h.calls("Spawn")), store.admissions
			h.advance(testProbe)

			if tc.roleHeld {
				c, stored := h.claim(), h.store.load(h.token)
				if !stored.UnfinishedLaunch() || c.Locator != nil || store.admissions != admissions ||
					len(h.calls("Spawn")) != spawned || len(h.calls("Resume")) != resumed {
					t.Fatalf("while the listener names the session the relaunch would leave, the claim is %s (stored %s) with locator %+v after %d admissions; want it waiting launching with none and no admission",
						c.State, stored.State, c.Locator, store.admissions-admissions)
				}
				if !c.MessageMarked() || !stored.MessageMarked() {
					t.Fatalf("the waiting claim is marked %s in memory and %s in the store, want the mark kept in both", c.MessageMarkAt, stored.MessageMarkAt)
				}
				roleHeld = false
				h.advance(testProbe)
			}

			c, stored := h.claim(), h.store.load(h.token)
			h.m.mu.Lock()
			waiting := h.m.relaunch
			_, armed := h.m.timers[TimerRelaunch]
			h.m.mu.Unlock()
			if c.MessageMarked() || stored.MessageMarked() {
				t.Fatalf("the claim is marked %s in memory and %s in the store; want the mark ended in both", c.MessageMarkAt, stored.MessageMarkAt)
			}
			if !tc.launches {
				if n := len(h.calls("Resume")) + len(h.calls("Spawn")); n != resumed+spawned || c.State != StateQueued || c.Locator != nil ||
					waiting != nil || armed || stored.State != StateQueued {
					t.Fatalf("the stale relaunch made %d launches and left the claim %s (stored %s) with locator %+v, retry %+v, timer armed %t; want no launch and queued in both with no retry",
						n-resumed-spawned, c.State, stored.State, c.Locator, waiting, armed)
				}
				if tc.refusal == nil && store.admissions != admissions {
					t.Fatalf("the stale relaunch asked the store for %d admissions at the open epoch; want none for a claim holding no task of the open run",
						store.admissions-admissions)
				}
				if tc.kept && (c.Pending == nil || c.Pending.ID != tc.task.ID) {
					t.Fatalf("the ended claim holds %+v, want the task %s of no phase kept for its next start", c.Pending, tc.task.ID)
				}
				return
			}
			wantResumes, wantSpawns := resumed+1, spawned
			if tc.fresh {
				wantResumes, wantSpawns = resumed, spawned+1
			}
			if r, s := len(h.calls("Resume")), len(h.calls("Spawn")); r != wantResumes || s != wantSpawns {
				t.Fatalf("the stale relaunch made %d resumes and %d spawns, want %d and %d", r-resumed, s-spawned, wantResumes-resumed, wantSpawns-spawned)
			}
			if c.State != StateLaunching || c.Locator == nil || c.TreeEpoch != 2 || stored.TreeEpoch != 2 {
				t.Fatalf("the claim is %s with locator %+v at epoch %d (stored %d), want launching with a process at the open epoch 2",
					c.State, c.Locator, c.TreeEpoch, stored.TreeEpoch)
			}
			if string(c.SessionAgent) != cmp.Or(tc.agent, string(claimOf().SessionAgent)) || stored.SessionAgent != c.SessionAgent {
				t.Fatalf("the launched claim's session is of agent %q (stored %q), want %q", c.SessionAgent, stored.SessionAgent, cmp.Or(tc.agent, string(claimOf().SessionAgent)))
			}
			if store.admissions != admissions+1 {
				t.Fatalf("the stale relaunch asked the store for %d admissions, want the one at the open epoch", store.admissions-admissions)
			}
			if p := c.Pending; p == nil || p.ID != tc.task.ID {
				t.Fatalf("the relaunched claim holds %+v, want the open run's task %s kept for its agent", p, tc.task.ID)
			}
			if c.Budgets != (Budgets{}) || stored.Budgets != (Budgets{}) {
				t.Fatalf("the claim is launched with budgets %+v (stored %+v), want the run before's spent attempts started afresh", c.Budgets, stored.Budgets)
			}
			if !tc.budget {
				return
			}
			// One more prompt retirement in the reopened run relaunches the claim rather than
			// failing it: the retirement of the closed run counts against nothing.
			h.relaunched()
			for range testLimits().PromptFailures - 1 {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.advance(testRPC)
			if got := h.claim(); got.State == StateFailed {
				t.Fatalf("the next prompt retirement failed the claim (%q), want it relaunched with the budget of the reopened run", got.Failure)
			}
			if got := h.claim(); got.Budgets.PromptRetires != 1 {
				t.Fatalf("after the next retirement the claim has %d prompt retirements, want the first of the reopened run", got.Budgets.PromptRetires)
			}
		})
	}
}

// queuedAnswersLost is a store whose claim writes that record the claim queued — PutClaim, and
// ReleaseHolds, which writes the claim with the names it frees — commit and then answer as a write
// whose answer the claim-write deadline cut off, as a commit whose answer a dropped connection lost.
// An admission is written through the store it wraps and answered.
type queuedAnswersLost struct{ *memStore }

func (s *queuedAnswersLost) PutClaim(ctx context.Context, c Claim) (bool, error) {
	over, err := s.memStore.PutClaim(ctx, c)
	if err != nil || c.State != StateQueued {
		return over, err
	}
	return false, fmt.Errorf("put claim %s: %w", c.Token, context.DeadlineExceeded)
}

func (s *queuedAnswersLost) ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, bool, error) {
	freed, over, err := s.memStore.ReleaseHolds(ctx, c, holds)
	if err != nil || c.State != StateQueued {
		return freed, over, err
	}
	return nil, false, fmt.Errorf("release the holds of claim %s: %w", c.Token, context.DeadlineExceeded)
}

// An end of the claim's session whose queued write committed, and whose answer was lost, leaves
// memory not knowing the row is queued; every repair of that write at a decision's head loses its
// answer too. A wake then marks the queued row, and the daemon posts the mark. A start's spawn then
// admits the claim again over the row, still queued, which keeps the wake's mark (store.PutClaim).
// Memory takes the mark the admission answers, the one its row holds, so memory and the row agree
// on it after the admission and the launch after it.
//
// The negative control is revive guessing what the row held from the last claim write it saw
// answered (Machine.rowState, idle here), which ends memory's mark while the row keeps it.
func TestAnAdmissionAfterAnEndWhoseAnswerWasLostTakesTheMarkItsRowHolds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.m.deps.Store = &queuedAnswersLost{memStore: h.store}
	if err := h.handle(RequestEnd{Claim: h.token}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the end whose answer was lost answered %v, want the lost answer", err)
	}
	if c, stored := h.claim(), h.store.load(h.token); c.State != StateQueued || stored.State != StateQueued {
		t.Fatalf("after the end the claim is %s and its row %s, want both queued", c.State, stored.State)
	}
	h.m.mu.Lock()
	unsure := h.m.rowState != StateQueued
	h.m.mu.Unlock()
	if !unsure {
		t.Fatal("control: the end's lost answer left memory sure the row is queued, so this test proves nothing of a lost answer")
	}
	woken := h.clock.Now()
	h.markMessage(h.m, woken)
	if c, stored := h.claim(), h.store.load(h.token); !c.MessageMarkAt.Equal(woken) || !stored.MessageMarkAt.Equal(woken) {
		t.Fatalf("the wake's mark stands %s in memory and %s in the row, want %s in both", c.MessageMarkAt, stored.MessageMarkAt, woken)
	}

	h.must(RequestSpawn{Claim: h.token, Exempt: true})

	c, stored := h.claim(), h.store.load(h.token)
	if c.State == StateQueued || stored.State == StateQueued {
		t.Fatalf("the spawn left the claim %s and its row %s, want it launched", c.State, stored.State)
	}
	if !stored.MessageMarkAt.Equal(woken) || !c.MessageMarkAt.Equal(stored.MessageMarkAt) {
		t.Fatalf("after the admission the mark is %s in memory and %s in the row, want the wake's mark %s in both",
			c.MessageMarkAt, stored.MessageMarkAt, woken)
	}
}

// A retirement whose relaunch is checked once the stop has landed, but whose launch the store does
// not write, has started nothing: the process it let go is stopped, and the claim records none. It
// keeps the claim's task and tries the same launch again at the probe interval, as an unchecked
// relaunch does, until the write lands: nothing else would launch a claim that records no process
// before a restart. The relaunched agent is handed the task once it is ready.
func TestARetirementWhoseRelaunchTheStoreDoesNotWriteKeepsItsTaskAndRelaunchesAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Phase: phase.Implementing})
	retired := h.locator()
	// The stop lands, and from then on the store takes no claim write.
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

// failingWritesSuspend is a stop that lands, after which the store refuses every claim write.
type failingWritesSuspend struct {
	*fake.Runtime
	store *memStore
}

func (r *failingWritesSuspend) Stop(ctx context.Context, loc runtime.Locator) error {
	r.store.fail("PutClaim", errBoom)
	return r.Runtime.Stop(ctx, loc)
}

// A waiting relaunch lives exactly as long as its timer: whatever lets the claim's process go
// disarms the retry and drops the relaunch with it, so nothing can run it afterwards.
func TestWhatLetsAWaitingRelaunchsClaimGoDropsTheRelaunchWithItsTimer(t *testing.T) {
	t.Parallel()
	store := &epochStore{epoch: 1}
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

// A prompt retirement whose relaunch the tree lifecycle refuses keeps the process and leaves its
// prompt count one short of the limit (chargePrompt), so once launches are allowed again the next
// prompt failure retires the process and relaunches the same session.
func TestAPromptRetirementTheTreeLifecycleRefusesIsTriedAgainAtTheNextPromptFailure(t *testing.T) {
	t.Parallel()
	store := &epochStore{epoch: 1}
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
	h.observe(runtime.Alive) // the sweep sends the task again
	h.advance(testRPC)       // and its prompt starts no turn either

	h.wantCalls("Stop", 1)
	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{PromptRetires: 1})
	if p := h.claim().Pending; p == nil || p.Phase != phase.Implementing {
		t.Errorf("after the retirement the pending task is %+v, want the phase's task kept", p)
	}
}
