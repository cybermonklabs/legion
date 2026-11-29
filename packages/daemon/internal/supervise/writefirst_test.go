package supervise

// A decision of the daemon that ends a claim's process revokes the agent's capability, stops its
// pod-session registration and sends the clean stop of its Envoy session only once its claim write
// landed or failed owed (R3 of dispatch://INFRA-4099's spec, D6 of its plan). A decision whose stop
// is best effort writes before it stops; a suspension of a live process and a stop or a close
// (suspendNow, end) ask the runtime first, and a refusal of the runtime writes nothing; so does a
// decision that replaces the process with a relaunch in the same decision (suspendProcess), whose
// record is the relaunch's launching write. A refused write acts on nothing more; a write the
// window after a refusal holds back acts once a later write lands (D5).

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// stopCounter is a Registrar that counts the pod-session registrations a machine starts and the
// stops of each.
type stopCounter struct {
	mu               sync.Mutex
	started, stopped int
}

func (r *stopCounter) KeepPodSession(context.Context, PodSession) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.stopped++
	}, nil
}

func (*stopCounter) ReleasePodSessions(context.Context, []string) error { return nil }

func (r *stopCounter) counts() (started, stopped int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started, r.stopped
}

// cleanStopCounter counts the clean stops of an Envoy session the machine tells the daemon of
// (Deps.SessionGone).
type cleanStopCounter struct {
	mu    sync.Mutex
	count int
}

func (c *cleanStopCounter) gone(string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
}

func (c *cleanStopCounter) told() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count
}

// failWith makes err the answer of every claim write the store refuses from now on (refuseWhere):
// a refusal of the row, or a failure the rule owes.
func (s *refusingStore) failWith(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// recordFirst is a machine over a claim in a refusingStore, with a broker that records the
// revocations of the agent's capability, a registrar that counts the stops of the pod-session
// registration and a count of the clean stops of the agent's Envoy session, its process in an
// issue pod so that its session is registered for the pod to trade.
type recordFirst struct {
	*harness
	s          *refusingStore
	broker     *fakeEnroller
	registrar  *stopCounter
	cleanStops *cleanStopCounter
	pause      *pauseFlag
}

func recordFirstHarness(t *testing.T, c Claim) *recordFirst {
	t.Helper()
	r := &recordFirst{registrar: &stopCounter{}, cleanStops: &cleanStopCounter{}, pause: &pauseFlag{}}
	r.harness, r.s = refusingHarness(t, c, func(h *harness) {
		r.broker = &fakeEnroller{now: h.clock.Now}
		h.deps.Secrets, h.deps.Registrar, h.deps.Paused = r.broker, r.registrar, r.pause.Paused
		h.deps.SessionGone = r.cleanStops.gone
	})
	return r
}

// reachEnrolled walks the claim to state, its process in the issue pod, its agent's capability
// enrolled at the broker and its session registered for the pod: launched, the shim's hello with
// the pod's identity, registered, ready, and through a task for working and idle, as reach walks
// it. A claim that records a session is enrolled and registered at its hello, so it can stop
// short of a registration (StateShimConnected).
func (r *recordFirst) reachEnrolled(state ClaimState) {
	h := r.harness
	h.t.Helper()
	h.rt.ScriptSpawn(inIssuePod(h.token, h.generation()+1))
	h.rt.ScriptResume(inIssuePod(h.token, h.generation()+1))
	h.launch()
	h.helloWithIdentity()
	steps := []ClaimState{StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle}
	for _, step := range steps {
		switch step {
		case StateRegistered:
			h.register()
		case StateReady:
			h.ready()
		case StateWorking:
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			h.must(StreamTurnStart{Claim: h.token})
		case StateIdle:
			h.must(StreamTurnEnd{Claim: h.token})
		}
		h.wantState(step)
		if step == state {
			break
		}
	}
	if c := h.claim(); c.Enrollment == nil {
		h.t.Fatalf("control: the claim reached %s holding no enrollment", h.state())
	}
	if started, _ := r.registrar.counts(); started != 1 {
		h.t.Fatalf("control: %d registrations of the pod's session were started, want 1", started)
	}
}

// acted is what the decisions so far asked of the world outside the machine: the runtime's stops
// and releases, the broker's revocations, the registrar's stops and the clean stops of the Envoy
// session.
type acted struct{ suspends, releases, revocations, registrationStops, cleanStops int }

// wantMemoryIsTheRow is the harness's for a process in an issue pod: the pods an agent registered
// in are memory's alone, which the rebuild keeps (D3 of dispatch://INFRA-4099's plan), so they are
// left out of the claims compared.
func (r *recordFirst) wantMemoryIsTheRow() {
	r.t.Helper()
	fresh, quiet := r.rowMachine()
	defer quiet()
	want := fresh.Claim()
	want.RegisteredPods = RegisteredPods{}
	for what, got := range map[string]Claim{"Claim": r.claim(), "View": r.m.View().Claim} {
		got.RegisteredPods = RegisteredPods{}
		if !reflect.DeepEqual(got, want) {
			r.t.Fatalf("%s answers\n%+v\nwant the claim of the row\n%+v", what, got, want)
		}
	}
}

func (r *recordFirst) acted() acted {
	_, stopped := r.registrar.counts()
	return acted{suspends: len(r.rt.CallsOf("Suspend")), releases: len(r.rt.CallsOf("Release")),
		revocations: len(r.broker.revocations()), registrationStops: stopped, cleanStops: r.cleanStops.told()}
}

// since is what the decisions asked of the world after before was read.
func (a acted) since(before acted) acted {
	return acted{a.suspends - before.suspends, a.releases - before.releases,
		a.revocations - before.revocations, a.registrationStops - before.registrationStops,
		a.cleanStops - before.cleanStops}
}

// staleTimer is an event every state decides by its fence, after the head of the decision has
// made the write the machine owes (repair): a timer no arming of this machine made.
func (h *harness) staleTimer() error {
	return h.handle(Timer{Claim: h.token, Kind: TimerProbe, Generation: h.generation(), Seq: 1 << 40})
}

// daemonDecision is one row of D6 of dispatch://INFRA-4099's plan: a decision of the daemon that
// ends the claim's process, brought to the moment before it (before), the claim writes that are
// its record (record), the decision itself (decide), the state its record writes (to), what it
// asks of the world before its record whatever the store answers (first), and all it asks of the
// world once its record is written or owed (acts, first included).
//
// first is the runtime's stop or release of a suspension of a live process, of a stop or a close
// and of a relaunching retirement or deadline (suspendNow, end, suspendProcess), which keep that
// call before their record; refuse makes the runtime refuse it, and runtimeRefused is the state
// memory and the row read after that refusal, "" for the state they read before the decision. A
// decision whose stop is best effort stops nothing before its record and has no refuse; a death's
// first is the clean stop its judgement sends (died).
//
// landed is all a relaunching retirement or deadline (suspendProcess) asks of the world once its
// launching write has landed, first included; the zero value for every other decision.
type daemonDecision struct {
	name           string
	claim          func() Claim
	before         func(r *recordFirst)
	record         func(method string, c Claim) bool
	decide         func(r *recordFirst) error
	to             ClaimState
	first, acts    acted
	refuse         func(h *harness, err error)
	runtimeRefused ClaimState
	landed         acted
}

// writesState picks the claim writes of a claim in state.
func writesState(state ClaimState) func(string, Claim) bool {
	return func(_ string, c Claim) bool { return c.State == state }
}

// daemonDecisions is the decisions of D6, one row each, with the failing branches of a prompt
// retirement and of a registration deadline: first those whose stop is best effort, then the
// suspensions of a live process (suspendNow), then the stops and the closes (end), and last the
// relaunching branches of a prompt retirement and of a registration deadline (suspendProcess).
func daemonDecisions() []daemonDecision {
	withBudgets := func(b Budgets) func() Claim {
		return func() Claim {
			c := queuedClaim()
			c.Budgets = b
			return c
		}
	}
	recordsSession := func() Claim {
		c := queuedClaim()
		c.Session, c.SessionFile, c.Generation = session, sessionFile, 1
		return c
	}
	died := acted{cleanStops: 1}
	stoppedAfter := acted{suspends: 1, revocations: 1, registrationStops: 1}
	stoppedAndToldAfter := acted{suspends: 1, revocations: 1, registrationStops: 1, cleanStops: 1}
	releasedAfter := acted{releases: 1, revocations: 1, registrationStops: 1}
	suspendedFirst, releasedFirst := acted{suspends: 1}, acted{releases: 1}
	// A relaunch whose launching write fails owed stops the process it let go once more, since no
	// start is coming to wait it out (writeTry).
	relaunchOwed := acted{suspends: 2, revocations: 1, registrationStops: 1}
	refuseSuspend := func(h *harness, err error) { h.rt.FailSuspend(err) }
	refuseRelease := func(h *harness, err error) { h.rt.FailRelease(err) }
	heldOverATurn := func(r *recordFirst) {
		r.reachEnrolled(StateWorking)
		if err := r.handle(RequestSuspend{Claim: r.token, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
			r.t.Fatalf("control: the suspension of a working claim answered %v, want it held", err)
		}
	}
	return []daemonDecision{
		{
			name: "a failure: the death that spends the deaths", claim: withBudgets(Budgets{Deaths: 2}),
			before: func(r *recordFirst) { r.reachEnrolled(StateWorking) },
			record: writesState(StateFailed),
			decide: func(r *recordFirst) error {
				return r.handle(RuntimeObservation{Observation: runtime.Observation{Locator: r.locator(), Kind: runtime.Gone, At: r.clock.Now()}})
			},
			to: StateFailed, first: died, acts: stoppedAndToldAfter,
		},
		{
			name: "a failure at the last prompt retirement", claim: withBudgets(Budgets{PromptFailures: 2, PromptRetires: 1}),
			before: func(r *recordFirst) {
				r.reachEnrolled(StateReady)
				r.must(RequestDeliver{Claim: r.token, Task: "implement the plan"})
			},
			record: writesState(StateFailed),
			decide: func(r *recordFirst) error { return r.fireNow(TimerTurn) },
			to:     StateFailed, acts: stoppedAfter,
		},
		{
			name: "a failure at the registration deadline with the launch budget spent", claim: func() Claim {
				c := recordsSession()
				c.Budgets.LaunchFailures = 2
				return c
			},
			before: func(r *recordFirst) { r.reachEnrolled(StateShimConnected) },
			record: writesState(StateFailed),
			decide: func(r *recordFirst) error { return r.fireNow(TimerRegistration) },
			to:     StateFailed, acts: stoppedAfter,
		},
		{
			name: "a tree root's exit", claim: rootClaim,
			before: func(r *recordFirst) { r.reachEnrolled(StateReady) },
			record: writesState(StateSuspended),
			decide: func(r *recordFirst) error {
				return r.handle(RequestExit{Claim: r.token, Generation: r.generation(), Session: session, Reason: "done"})
			},
			to: StateSuspended, acts: stoppedAndToldAfter,
		},
		{
			name: "a worker's exit", claim: queuedClaim,
			before: func(r *recordFirst) { r.reachEnrolled(StateIdle) },
			record: writesState(StateRetired),
			decide: func(r *recordFirst) error {
				return r.handle(RequestExit{Claim: r.token, Generation: r.generation(), Session: session, Reason: "done"})
			},
			to: StateRetired, acts: releasedAfter,
		},
		{
			name: "the suspension over a process found gone: a death under a held suspension", claim: queuedClaim,
			before: heldOverATurn,
			record: writesState(StateSuspended),
			decide: func(r *recordFirst) error {
				return r.handle(RuntimeObservation{Observation: runtime.Observation{Locator: r.locator(), Kind: runtime.Gone, At: r.clock.Now()}})
			},
			to: StateSuspended, first: died, acts: stoppedAndToldAfter,
		},
		{
			// The read of the process is the first report of its death, so no death was judged
			// and the suspension sends the dead session's clean stop itself, once its record is
			// written: before the runtime's stop of the dead process, whatever that stop answers
			// (suspendOverADeadProcess). The take-back of the dead turn's task is written before
			// the record, and lands. The control: the clean stop sent once the take-back has
			// landed, before the suspension's record, as 1c72243b left it, records that stop in
			// the refused row.
			name: "the suspension over a process found gone: a suspension over a process the read found gone", claim: queuedClaim,
			before: func(r *recordFirst) {
				r.reachEnrolled(StateWorking)
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if got := r.m.ReadProcess(r.ctx); got != ProcessGone {
					r.t.Fatalf("control: the read of the claim's process answered %q, want %q", got, ProcessGone)
				}
			},
			record: writesState(StateSuspended),
			decide: func(r *recordFirst) error {
				return r.handle(RequestSuspend{Claim: r.token, Reason: "a fresh session was asked for", By: SuspendedByOperator, NeverHold: true})
			},
			to: StateSuspended, acts: stoppedAndToldAfter,
		},
		{
			name: "the suspension with no process: a waiting relaunch that a held suspension ends", claim: queuedClaim,
			before: func(r *recordFirst) {
				// The launching write fails owed, so the launch waits for the probe interval with
				// no process, and the suspension is held for it.
				r.s.failWith(brokenConnection())
				r.s.refuseWhere(writesState(StateLaunching))
				_ = r.handle(RequestSpawn{Claim: r.token})
				r.wantState(StateLaunching)
				if err := r.handle(RequestSuspend{Claim: r.token, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
					r.t.Fatalf("control: the suspension of a launch waiting with no process answered %v, want it held", err)
				}
				r.s.refuseWhere(nil)
				r.staleTimer() // the owed launching write is made, so the row holds the launch
			},
			record: writesState(StateSuspended),
			decide: func(r *recordFirst) error { return r.fireNow(TimerRelaunch) },
			to:     StateSuspended,
		},
		{
			name: "the suspension of a live process: an operator's suspension of an idle claim", claim: queuedClaim,
			before: func(r *recordFirst) { r.reachEnrolled(StateIdle) },
			record: writesState(StateSuspended),
			decide: func(r *recordFirst) error {
				return r.handle(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
			},
			to: StateSuspended, first: suspendedFirst, acts: stoppedAndToldAfter, refuse: refuseSuspend,
		},
		{
			name: "the suspension of a live process: a held suspension at its turn's end", claim: queuedClaim,
			before: heldOverATurn,
			record: writesState(StateSuspended),
			decide: func(r *recordFirst) error { return r.handleQuiet(StreamTurnEnd{Claim: r.token}) },
			to:     StateSuspended, first: suspendedFirst, acts: stoppedAndToldAfter, refuse: refuseSuspend,
			// The turn's end is recorded all the same, and the hold stays for its retry.
			runtimeRefused: StateIdle,
		},
		{
			name: "the suspension of a live process: a project pause's stop of an idle claim", claim: queuedClaim,
			before: func(r *recordFirst) {
				r.reachEnrolled(StateIdle)
				r.pause.set(7)
			},
			record: func(method string, c Claim) bool { return method == "PauseStopped" },
			decide: func(r *recordFirst) error { return r.handle(pauseStop(r.token, 7)) },
			to:     StateSuspended, first: suspendedFirst, acts: stoppedAndToldAfter, refuse: refuseSuspend,
		},
		{
			name: "a stop: the operator's stop of an idle claim", claim: queuedClaim,
			before: func(r *recordFirst) { r.reachEnrolled(StateIdle) },
			record: writesState(StateRetired),
			decide: func(r *recordFirst) error { return r.handle(RequestStop{Claim: r.token, By: SuspendedByOperator}) },
			to:     StateRetired, first: releasedFirst, acts: releasedAfter, refuse: refuseRelease,
		},
		{
			name: "a close: the workflow's close of the tree", claim: queuedClaim,
			before: func(r *recordFirst) { r.reachEnrolled(StateIdle) },
			record: writesState(StateRetired),
			decide: func(r *recordFirst) error { return r.handle(RequestTreeClose{Claim: r.token}) },
			to:     StateRetired, first: releasedFirst, acts: releasedAfter, refuse: refuseRelease,
		},
		{
			name: "a close: the workflow's close of an issue as done", claim: queuedClaim,
			before: func(r *recordFirst) { r.reachEnrolled(StateIdle) },
			record: writesState(StateRetired),
			decide: func(r *recordFirst) error { return r.handle(RequestIssueClose{Claim: r.token}) },
			to:     StateRetired, first: releasedFirst, acts: releasedAfter, refuse: refuseRelease,
		},
		{
			name: "a close: the operator's close of a tree no workflow issue backs", claim: rootClaim,
			before: func(r *recordFirst) { r.reachEnrolled(StateIdle) },
			record: writesState(StateRetired),
			decide: func(r *recordFirst) error { return r.handle(RequestOperatorClose{Claim: r.token}) },
			to:     StateRetired, first: releasedFirst, acts: releasedAfter, refuse: refuseRelease,
		},
		{
			name: "a relaunch: a prompt retirement that is not the last", claim: withBudgets(Budgets{PromptFailures: 2}),
			before: func(r *recordFirst) {
				r.reachEnrolled(StateReady)
				r.must(RequestDeliver{Claim: r.token, Task: "implement the plan"})
			},
			record: writesState(StateLaunching),
			decide: func(r *recordFirst) error { return r.fireNow(TimerTurn) },
			to:     StateLaunching, first: suspendedFirst, acts: relaunchOwed, landed: stoppedAfter,
			refuse: refuseSuspend,
			// The take-back of the prompt's task is written all the same, and the claim stays ready
			// over its process.
			runtimeRefused: StateReady,
		},
		{
			name: "a relaunch: a registration deadline whose count does not spend the launch budget", claim: recordsSession,
			before: func(r *recordFirst) { r.reachEnrolled(StateShimConnected) },
			record: writesState(StateLaunching),
			decide: func(r *recordFirst) error { return r.fireNow(TimerRegistration) },
			to:     StateLaunching, first: suspendedFirst, acts: relaunchOwed, landed: stoppedAfter,
			refuse: refuseSuspend,
		},
	}
}

// fireNow decides the timer of kind the machine holds armed, as its firing would, and answers the
// decision's error, which a firing logs rather than returns (fire). The timer's own firing later
// is fenced out: the decision took it off the machine.
func (h *harness) fireNow(kind TimerKind) error {
	h.t.Helper()
	h.m.mu.Lock()
	a, armed := h.m.timers[kind]
	generation := h.m.claim.Generation
	h.m.mu.Unlock()
	if !armed {
		h.t.Fatalf("control: no %s timer is armed", kind)
	}
	return h.handle(Timer{Claim: h.token, Kind: kind, Generation: generation, Seq: a.seq, DeliveryID: a.deliveryID})
}

// A decision of the daemon whose record the store refuses revokes nothing, stops no registration
// and sends no clean stop (c-daemon-decisions of dispatch://INFRA-4099's verification): one whose
// stop is best effort stops nothing either, and a suspension of a live process, a stop or a close,
// or a relaunching retirement or deadline has made only the runtime's stop or release it makes
// before its record. Memory and the row read as they did before the decision, and the decision
// answers the store's refusal. A suspension of a live process, a stop or a close, or a relaunching
// retirement or deadline whose stop or release the runtime refuses writes no record at all: it
// answers the runtime's refusal, and memory and the row stand as they were.
func TestADaemonDecisionWhoseRecordIsRefusedActsOnNothing(t *testing.T) {
	for _, tc := range daemonDecisions() {
		t.Run(tc.name, func(t *testing.T) {
			r := recordFirstHarness(t, tc.claim())
			tc.before(r)
			r.s.failWith(checkRefusal())
			before, memory, row := r.acted(), r.state(), r.store.load(r.token).State
			r.s.refuseWhere(tc.record)

			err := tc.decide(r)

			if !errors.Is(err, r.s.err) {
				t.Fatalf("the decision answered %v, want the store's refusal", err)
			}
			if got := r.acted().since(before); got != tc.first {
				t.Errorf("the refused decision asked the world for %+v, want only the %+v it asks before its record", got, tc.first)
			}
			if got, stored := r.state(), r.store.load(r.token).State; got != memory || stored != row {
				t.Errorf("after the refused decision memory reads %s and the row %s, want %s and %s as before it", got, stored, memory, row)
			}
			r.wantMemoryIsTheRow()
		})
		if tc.refuse == nil {
			continue
		}
		t.Run(tc.name+", the runtime refusing its stop", func(t *testing.T) {
			r := recordFirstHarness(t, tc.claim())
			tc.before(r)
			r.s.failWith(checkRefusal())
			before, memory, row, mark := r.acted(), r.state(), r.store.load(r.token).State, r.s.mark()
			// A record the decision tried to write would be refused, and counted as such.
			r.s.refuseWhere(tc.record)
			tc.refuse(r.harness, errBoom)

			err := tc.decide(r)

			if !errors.Is(err, errBoom) {
				t.Fatalf("the decision answered %v, want the runtime's refusal", err)
			}
			if got := r.acted().since(before); got != tc.first {
				t.Errorf("the decision the runtime refused asked the world for %+v, want only the %+v the runtime refused", got, tc.first)
			}
			writes := r.s.since(mark)
			for _, call := range writes {
				if strings.HasSuffix(call, refusedCall) {
					t.Fatalf("the decision the runtime refused asked for its record (%q), want no record written", writes)
				}
			}
			if tc.runtimeRefused == "" && len(writes) != 0 {
				t.Fatalf("the decision the runtime refused made the claim writes %q, want none", writes)
			}
			if tc.runtimeRefused != "" {
				memory, row = tc.runtimeRefused, tc.runtimeRefused
			}
			if got, stored := r.state(), r.store.load(r.token).State; got != memory || stored != row {
				t.Errorf("after the runtime's refusal memory reads %s and the row %s, want %s and %s", got, stored, memory, row)
			}
		})
	}
}

// A decision of the daemon whose record fails owed acts, and the write stays owed: the claim's next
// decision writes the row (R3 of dispatch://INFRA-4099's spec).
func TestADaemonDecisionWhoseRecordIsOwedActsAndTheRepairWritesIt(t *testing.T) {
	for _, tc := range daemonDecisions() {
		t.Run(tc.name, func(t *testing.T) {
			r := recordFirstHarness(t, tc.claim())
			tc.before(r)
			r.s.failWith(brokenConnection())
			before, row := r.acted(), r.store.load(r.token).State
			r.s.refuseWhere(tc.record)

			err := tc.decide(r)

			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != brokenConnection().Code {
				t.Fatalf("the decision answered %v, want the store's failure", err)
			}
			if got := r.acted().since(before); got != tc.acts {
				t.Errorf("the decision whose record is owed asked the world for %+v, want %+v", got, tc.acts)
			}
			if got, stored := r.state(), r.store.load(r.token).State; got != tc.to || stored != row {
				t.Fatalf("memory reads %s and the row %s, want %s in memory and the row %s it held", got, stored, tc.to, row)
			}
			r.m.mu.Lock()
			owed := r.m.owedWrite != nil
			r.m.mu.Unlock()
			if !owed {
				t.Fatal("the failed record is not owed")
			}

			r.s.refuseWhere(nil)
			_ = r.staleTimer()
			if stored := r.store.load(r.token).State; stored != tc.to {
				t.Fatalf("after the claim's next decision the row reads %s, want %s", stored, tc.to)
			}
			if got := r.acted().since(before); got != tc.acts {
				t.Errorf("the repair asked the world for %+v in all, want the %+v the decision asked once", got, tc.acts)
			}
		})
	}
}

// A retirement or a registration deadline that relaunches its claim's process in the same decision
// stops the process first and leaves what the let-go ends outside the machine to the relaunch's
// launching write, its record (suspendProcess; D6 of dispatch://INFRA-4099's plan): when that write
// reaches the store, the runtime's stop is all the decision has asked of the world, and once it
// has landed the agent's capability is revoked and its pod-session registration stopped, each once.
func TestARelaunchingDecisionActsOnlyOnceItsLaunchingWriteLands(t *testing.T) {
	for _, tc := range daemonDecisions() {
		if tc.landed == (acted{}) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			r := recordFirstHarness(t, tc.claim())
			tc.before(r)
			before := r.acted()
			var atRecord *acted
			// Every write lands; the first that is the decision's record reads what was asked of
			// the world by then.
			r.s.refuseWhere(func(method string, c Claim) bool {
				if atRecord == nil && tc.record(method, c) {
					asked := r.acted().since(before)
					atRecord = &asked
				}
				return false
			})

			if err := tc.decide(r); err != nil {
				t.Fatalf("the decision answered %v, want its launching write landed", err)
			}

			if atRecord == nil {
				t.Fatal("the decision made no launching write")
			}
			if *atRecord != tc.first {
				t.Errorf("when its launching write reached the store the decision had asked the world for %+v, want only the %+v it asks before its record", *atRecord, tc.first)
			}
			if got := r.acted().since(before); got != tc.landed {
				t.Errorf("the decision whose launching write landed asked the world for %+v, want %+v", got, tc.landed)
			}
			if got, stored := r.state(), r.store.load(r.token).State; got != tc.to || stored != tc.to {
				t.Errorf("memory reads %s and the row %s, want %s in both", got, stored, tc.to)
			}
		})
	}
}

// An operator's suspension of an idle claim whose claim write the server refuses leaves the claim
// as the store holds it, in memory too, and the agent's capability standing (c-suspend-refused of
// dispatch://INFRA-4099's verification, the shape of INFRA-3577's N1). The runtime's stop comes
// before the record, as it always has (R3), so the process is stopped; the claim records it as the
// row does. A machine a daemon start builds over the row reads the same. Once the store takes
// writes and the window after the refusal has ended, a second suspension is written.
func TestASuspendWhoseWriteIsRefusedLeavesTheClaimAsStored(t *testing.T) {
	h := newHarness(t)
	broker := h.withSecrets()
	h.launch()
	h.helloWithIdentity()
	h.register()
	h.ready()
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if h.claim().Enrollment == nil {
		t.Fatal("control: the idle claim holds no enrollment")
	}
	process := h.locator()

	refusal := &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_suspended_by_check"`,
		Severity: "ERROR", ConstraintName: "claims_suspended_by_check"}
	h.store.fail("PutClaim", refusal)
	err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	if !errors.Is(err, refusal) {
		t.Fatalf("the refused suspension answered %v, want the server's refusal", err)
	}
	if got, stored := h.state(), h.store.load(h.token).State; got != StateIdle || stored != StateIdle {
		t.Fatalf("after the refused suspension memory reads %s and the row %s, want both idle", got, stored)
	}
	if revoked := broker.revocations(); len(revoked) != 0 {
		t.Fatalf("the broker revoked %v, want the agent's capability standing", revoked)
	}
	if loc := h.claim().Locator; loc == nil || *loc != process {
		t.Fatalf("the claim records the process %+v, want %+v as the row does", loc, process)
	}
	fresh, quiet := h.rowMachine()
	if got := fresh.Claim().State; got != StateIdle {
		quiet()
		t.Fatalf("a machine built from the store reads %s, want idle", got)
	}
	quiet()
	h.wantMemoryIsTheRow()

	h.store.fail("PutClaim", nil)
	h.advance(testProbe)
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); err != nil {
		t.Fatalf("the second suspension answered %v", err)
	}
	if got, stored := h.state(), h.store.load(h.token).State; got != StateSuspended || stored != StateSuspended {
		t.Fatalf("after the second suspension memory reads %s and the row %s, want both suspended", got, stored)
	}
}

// An operator's stop of a claim that holds its update round's unanswered task writes the retired
// claim with the delete of that task in one transaction (c-retire-failed of dispatch://INFRA-4099's
// verification, the shape of INFRA-3577's F2). The runtime's release comes before that write, as
// it always has (R3). A failure the rule owes leaves the retirement owed, the process released,
// and the claim's next decision writes the row retired with no delivery. A refusal leaves the claim
// as the store holds it, in memory too, the task held and the agent's capability standing, as a
// machine built from the store reads it.
func TestAStopWhoseRetireWriteFailsLeavesTheClaimAsStored(t *testing.T) {
	stopped := func(t *testing.T, fail error) (*harness, *fakeEnroller, Delivery, error) {
		t.Helper()
		h := updateHarness(t, PodUpdateContract)
		broker := h.withSecrets()
		h.launch()
		h.helloWithIdentity()
		h.reach(StateIdle)
		if h.claim().Enrollment == nil {
			t.Fatal("control: the idle claim holds no enrollment")
		}
		h.openUpdate(testRound, testReasons)
		ask := h.unsentAsk(testRound)
		h.store.fail("RetireDelivery", fail)
		err := h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator})
		return h, broker, ask, err
	}
	t.Run("owed", func(t *testing.T) {
		owed := brokenConnection()
		h, _, _, err := stopped(t, owed)
		if !errors.Is(err, owed) {
			t.Fatalf("the stop answered %v, want the store's failure", err)
		}
		h.wantState(StateRetired)
		if releases := h.rt.CallsOf("Release"); len(releases) != 1 {
			t.Fatalf("the runtime released %+v, want the process released once", releases)
		}
		h.m.mu.Lock()
		owing := h.m.owedWrite != nil && h.m.owedWrite.retire != ""
		h.m.mu.Unlock()
		if !owing {
			t.Fatal("the retirement is not owed")
		}
		if row := h.store.load(h.token); row.State != StateIdle {
			t.Fatalf("control: the failed write left the row %s, want idle", row.State)
		}

		h.store.fail("RetireDelivery", nil)
		if err := h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator}); err != nil {
			t.Fatalf("the claim's next decision answered %v", err)
		}
		row := h.store.load(h.token)
		if row.State != StateRetired || row.Pending != nil {
			t.Fatalf("after the claim's next decision the row reads %s holding %+v, want retired with no delivery", row.State, row.Pending)
		}
		if releases := h.rt.CallsOf("Release"); len(releases) != 1 {
			t.Fatalf("the runtime released %+v, want the one release", releases)
		}
	})
	t.Run("refused", func(t *testing.T) {
		refused := checkRefusal()
		h, broker, ask, err := stopped(t, refused)
		if !errors.Is(err, refused) {
			t.Fatalf("the stop answered %v, want the server's refusal", err)
		}
		for _, c := range []struct {
			what  string
			claim Claim
		}{{"memory", h.claim()}, {"the row", h.store.load(h.token)}} {
			if c.claim.State != StateIdle || c.claim.Pending == nil || c.claim.Pending.ID != ask.ID {
				t.Fatalf("%s reads %s holding %+v, want idle holding the round's task %s", c.what, c.claim.State, c.claim.Pending, ask.ID)
			}
		}
		if revoked := broker.revocations(); len(revoked) != 0 {
			t.Fatalf("the broker revoked %v, want the agent's capability standing", revoked)
		}
		fresh, quiet := h.rowMachine()
		defer quiet()
		if got := fresh.Claim(); got.State != StateIdle || got.Pending == nil || got.Pending.ID != ask.ID {
			t.Fatalf("a machine built from the store reads %s holding %+v, want idle with the task", got.State, got.Pending)
		}
		h.wantMemoryIsTheRow()
	})
}

// A decision of the daemon made in the window after a refused claim write, while the claim's
// writes wait (D5 of dispatch://INFRA-4099's plan), acts outside the machine only once its record
// is written, and the window's end writes that record with no other event of the claim's: once the
// decision lets the process go, no observation of it comes. A suspension of a live process stops
// the process first, as every one does, and at the window's end it revokes the agent's capability,
// stops the registration and sends the clean stop. At the window's end, a worker's exit releases the
// process, revokes and stops the registration, and a failure from a provider error that cannot
// clear stops the process, revokes, stops the registration and reports the failure. Where the write
// after the window is refused, nothing is ever revoked.
func TestADecisionInTheWindowAfterARefusalActsOnlyOnceItsRecordIsWritten(t *testing.T) {
	// inTheWindow is an idle claim, its capability enrolled and its session registered, in the
	// window a refused write opened: the queue of a task of the outbox's, written with the claim in
	// one transaction.
	inTheWindow := func(t *testing.T) *recordFirst {
		t.Helper()
		r := recordFirstHarness(t, queuedClaim())
		r.reachEnrolled(StateIdle)
		r.s.refuseCalls("PutClaimAndDelivery")
		if err := r.handle(RequestDeliver{Claim: r.token, ID: "row-7", Task: "read the plan", Row: 7}); !errors.Is(err, r.s.err) {
			t.Fatalf("control: the refused queue answered %v, want the store's refusal", err)
		}
		r.s.refuseWhere(nil)
		return r
	}
	for _, tc := range []struct {
		name   string
		decide func(r *recordFirst) error
		to     ClaimState
		// first is what the decision asks of the world before its record, and acts is all it asks
		// once its record is written, first included; reports is the durable reports it makes then.
		first, acts acted
		reports     []ClaimState
	}{
		{
			name:   "an operator's suspension of the live process",
			decide: func(r *recordFirst) error { return r.handle(RequestSuspend{Claim: r.token, By: SuspendedByOperator}) },
			to:     StateSuspended, first: acted{suspends: 1}, acts: acted{suspends: 1, revocations: 1, registrationStops: 1, cleanStops: 1},
		},
		{
			name: "a worker's exit",
			decide: func(r *recordFirst) error {
				return r.handle(RequestExit{Claim: r.token, Generation: r.generation(), Session: session, Reason: "done"})
			},
			to: StateRetired, acts: acted{releases: 1, revocations: 1, registrationStops: 1},
		},
		{
			name: "a failure from a provider error that cannot clear",
			decide: func(r *recordFirst) error {
				return r.handle(RequestTurnOutcome{Claim: r.token, Generation: r.generation(), Sequence: 1, Refused: true,
					HTTPStatus: 400, Unprompted: true, Message: "400 the provider refused the reminder's turn"})
			},
			to: StateFailed, acts: acted{suspends: 1, revocations: 1, registrationStops: 1}, reports: []ClaimState{StateFailed},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := inTheWindow(t)
			var mu sync.Mutex
			var reported []ClaimState
			r.m.OnDurableState(func(_ Claim, state ClaimState) {
				mu.Lock()
				defer mu.Unlock()
				reported = append(reported, state)
			})
			reports := func() []ClaimState {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(reported)
			}
			before := r.acted()

			if err := tc.decide(r); !errors.Is(err, errWritesWait) {
				t.Fatalf("the decision in the window answered %v, want its write held", err)
			}
			r.wantState(tc.to)
			if got := r.acted().since(before); got != tc.first {
				t.Fatalf("the decision in the window asked the world for %+v, want only the %+v it asks before its record", got, tc.first)
			}
			if stored := r.store.load(r.token).State; stored != StateIdle {
				t.Fatalf("the row reads %s in the window, want idle", stored)
			}
			if got := reports(); len(got) != 0 {
				t.Fatalf("the decision in the window reported %v before its record was written, want nothing", got)
			}

			// Only the clock moves, past the window's end: no event of the claim's comes.
			r.advance(testProbe)

			if stored := r.store.load(r.token).State; stored != tc.to {
				t.Fatalf("after the window's end the row reads %s, want %s", stored, tc.to)
			}
			if got := r.acted().since(before); got != tc.acts {
				t.Fatalf("after the window's end the decision asked the world for %+v, want %+v", got, tc.acts)
			}
			if got := reports(); !slices.Equal(got, tc.reports) {
				t.Fatalf("after the window's end the decision reported %v, want %v", got, tc.reports)
			}
			r.m.mu.Lock()
			timers := armedTimers(r.m.timers)
			r.m.mu.Unlock()
			if len(timers) != 0 {
				t.Fatalf("after the window's end the timers %v are armed, want none: the decision let the claim's process go", timers)
			}
		})
	}
	t.Run("the write after the window is refused, and nothing is ever revoked", func(t *testing.T) {
		r := inTheWindow(t)
		before := r.acted()
		if err := r.handle(RequestSuspend{Claim: r.token, By: SuspendedByOperator}); !errors.Is(err, errWritesWait) {
			t.Fatalf("the suspension in the window answered %v, want its write held", err)
		}
		r.s.refuseWhere(writesState(StateSuspended))
		for range 3 {
			r.advance(testProbe)
			_ = r.staleTimer()
		}
		stoppedFirst := acted{suspends: 1}
		if got := r.acted().since(before); got != stoppedFirst {
			t.Fatalf("a suspension whose record was refused asked the world for %+v, want only the stop %+v it made first", got, stoppedFirst)
		}
		if got, stored := r.state(), r.store.load(r.token).State; got != StateIdle || stored != StateIdle {
			t.Fatalf("memory reads %s and the row %s, want both idle", got, stored)
		}
		r.wantMemoryIsTheRow()
	})
}

// A write the window after a refused claim write holds back (D5 of dispatch://INFRA-4099's plan)
// owes nothing where its decision leaves nothing to do outside the machine: a queue of a task of the
// outbox's changes memory only once the store takes its write, so the window leaves no owed mark,
// and the first decision after the window makes no claim write for it and logs no write made good,
// whose line an operator reads only as the close of a write that did not take.
func TestAWriteTheWindowHeldWithNothingToActOnOwesNothing(t *testing.T) {
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	s.refuseCalls("PutClaim")
	if err := h.handle(StreamTurnStart{Claim: h.token}); !errors.Is(err, s.err) {
		t.Fatalf("control: the refused turn start answered %v, want the store's refusal", err)
	}
	s.refuseWhere(nil)
	if err := h.handle(RequestDeliver{Claim: h.token, ID: "row-7", Task: "read the plan", Row: 7}); !errors.Is(err, errWritesWait) {
		t.Fatalf("the queue in the window answered %v, want its write held", err)
	}
	h.m.mu.Lock()
	owed := h.m.owedWrite
	h.m.mu.Unlock()
	if owed != nil {
		t.Fatalf("the queue in the window left the owed mark %+v, want none: its decision changed nothing of memory", *owed)
	}

	mark := s.mark()
	h.advance(testProbe)
	_ = h.staleTimer()
	if asked := s.since(mark); len(asked) != 0 {
		t.Fatalf("the decisions after the window asked for the claim writes %v, want none", asked)
	}
	if lines := h.records.of(repairedWriteLine); len(lines) != 0 {
		t.Fatalf("the decisions after the window logged %d writes made good, want none", len(lines))
	}
}
