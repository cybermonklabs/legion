package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type displacementLaunch struct {
	rig   *podUpdateRig
	token claim.Token
	live  bool

	mu         sync.Mutex
	state      runtime.ActState
	readErr    error
	readsRT    bool
	stands     error
	beforeAsk  func(ctx context.Context)
	afterGo    func(ctx context.Context)
	failTry    func(ctx context.Context, spec runtime.SpawnSpec) error
	generation uint64
	start      runtime.StartIdentity
	round      bool
	bound      func(ctx context.Context) (context.Context, context.CancelFunc)
	takes      bool
	took       []string
	read       []runtime.RecordedAct
	asks       int
	displaced  int
	answers    []error
}

func newDisplacementLaunch(rig *podUpdateRig, role claim.Role, live bool) *displacementLaunch {
	l := &displacementLaunch{rig: rig, token: rig.tokens[role], live: live, state: runtime.ActUncertain}
	rig.rt.OnSpawn = func(ctx context.Context) error { return l.try(ctx, "Spawn") }
	rig.rt.OnResume = func(ctx context.Context) error { return l.try(ctx, "Resume") }
	return l
}

func (l *displacementLaunch) try(ctx context.Context, method string) error {
	calls := l.rig.rt.CallsOf(method)
	spec := calls[len(calls)-1].Spec
	if spec.Claim != l.token {
		return nil
	}
	l.mu.Lock()
	fail := l.failTry
	l.mu.Unlock()
	if fail != nil {
		if err := fail(ctx, spec); err != nil {
			return err
		}
	}
	return l.askAt(ctx, spec.Generation, spec.Start)
}

func (l *displacementLaunch) ask(ctx context.Context) error {
	return l.askAt(ctx, l.generation, l.start)
}

func (l *displacementLaunch) askAt(ctx context.Context, generation uint64, identity runtime.StartIdentity) error {
	l.mu.Lock()
	l.asks++
	before, after, bound, takes, round := l.beforeAsk, l.afterGo, l.bound, l.takes, l.round
	l.mu.Unlock()
	var taken *runtime.TakenPod
	if takes {
		var start *runtime.StartIdentity
		if !identity.IsZero() {
			start = &identity
		}
		op := l.rig.recordStartAct(podUpdateIssue, l.token, generation, start, runtime.VolumeAct("uid-sandbox"))
		taken = &runtime.TakenPod{Operation: op, Claim: l.token, Generation: generation, Start: identity, Issue: podUpdateIssue,
			PodUID: podUpdatePod, Act: runtime.VolumeAct("uid-sandbox")}
		l.mu.Lock()
		l.took = append(l.took, op)
		l.mu.Unlock()
	}
	if before != nil {
		before(ctx)
	}
	if bound != nil {
		var cancel context.CancelFunc
		ctx, cancel = bound(ctx)
		defer cancel()
	}
	err := l.rig.s.displacementHolds(ctx, runtime.Displacement{
		Claim: l.token, Issue: podUpdateIssue, Generation: generation, Start: identity, PodUID: podUpdatePod, Live: l.live,
		Round: round, Taken: taken,
		Read: func(ctx context.Context, act runtime.RecordedAct) (runtime.ActState, error) {
			l.mu.Lock()
			l.read = append(l.read, act)
			state, err, fromRuntime := l.state, l.readErr, l.readsRT
			l.mu.Unlock()
			if fromRuntime {
				err = l.rig.rt.ReadAct(ctx, podUpdateIssue, act, func(_ context.Context, read runtime.ActState) error { state = read; return nil })
			}
			return state, err
		},
		Stands: func(context.Context) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.stands
		},
	})
	if err == nil && after != nil {
		after(ctx)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answers = append(l.answers, err)
	if err == nil {
		l.displaced++
	}
	return err
}

func (l *displacementLaunch) set(edit func(l *displacementLaunch)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	edit(l)
}

func (l *displacementLaunch) takenOps() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.took)
}

func (l *displacementLaunch) counts() (asks, displaced int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asks, l.displaced
}

func (l *displacementLaunch) lastAnswer() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.answers) == 0 {
		return nil
	}
	return l.answers[len(l.answers)-1]
}

func (l *displacementLaunch) want(t *testing.T, when string, asks, displaced int) {
	t.Helper()
	if gotAsks, gotDisplaced := l.counts(); gotAsks != asks || gotDisplaced != displaced {
		t.Fatalf("%s: the launch asked %d times and displaced the Sandbox %d times (last answer %v); want %d asks and %d displacements",
			when, gotAsks, gotDisplaced, l.lastAnswer(), asks, displaced)
	}
}

func displacementWaits(err error) bool {
	return errors.Is(err, runtime.ErrDisplacementWaits) && errors.Is(err, supervise.ErrLaunchWaits) && errors.Is(err, wait.ErrWaiting)
}

func (r *podUpdateRig) recordAct(issue string, by claim.Token, gen uint64, act runtime.RecordedAct) string {
	return r.recordStartAct(issue, by, gen, nil, act)
}

func (r *podUpdateRig) recordStartAct(issue string, by claim.Token, gen uint64, start *runtime.StartIdentity, act runtime.RecordedAct) string {
	r.t.Helper()
	rec := replacementRecord{Claim: by, Generation: gen, Start: start, Why: "the test's launch replaces the pod"}
	if by == "" {
		rec = replacementRecord{Round: podUpdateRound, Reasons: podUpdateDrift, By: viaProcess.String()}
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		r.t.Fatal(err)
	}
	op := uuid.NewString()
	if err := r.st.RecordPodReplacement(r.ctx, podUpdateProject, store.PodReplacement{Operation: op, Issue: issue, PodUID: podUpdatePod,
		Act: act, Record: encoded}); err != nil {
		r.t.Fatalf("record the act %s on the Sandbox of %s: %v", op, issue, err)
	}
	return op
}

func (r *podUpdateRig) recordRaw(issue, raw string, act runtime.RecordedAct) string {
	r.t.Helper()
	op := uuid.NewString()
	if err := r.st.RecordPodReplacement(r.ctx, podUpdateProject, store.PodReplacement{Operation: op, Issue: issue, PodUID: podUpdatePod,
		Act: act, Record: []byte(raw)}); err != nil {
		r.t.Fatalf("record the act %s on the Sandbox of %s: %v", op, issue, err)
	}
	return op
}

func (r *podUpdateRig) forget(op string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `delete from pod_replacements where operation = $1`, op); err != nil {
		r.t.Fatalf("delete the record of act %s: %v", op, err)
	}
}

func (r *podUpdateRig) actStands(op string) bool {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from pod_replacements where operation = $1`, op).Scan(&n); err != nil {
		r.t.Fatalf("read the record of act %s: %v", op, err)
	}
	return n == 1
}

func heldStartRole(role claim.Role) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateQueued, contract: api.DaemonAPIVersion()}
}

func workingRole(role claim.Role) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateWorking, session: true, inPod: true, contract: api.DaemonAPIVersion()}
}

func (r *podUpdateRig) heldMachine(role claim.Role) *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	return m
}

func (r *podUpdateRig) start(role claim.Role) error {
	r.t.Helper()
	m := r.heldMachine(role)
	err := m.Handle(r.ctx, supervise.RequestSpawn{Claim: r.tokens[role]})
	testwait.Returns(r.t, "the machine's decisions in flight to end", m.Wait)
	return err
}

func (r *podUpdateRig) retry(role claim.Role) int {
	r.t.Helper()
	fired := r.clock.fireKind(supervise.TimerRelaunch)
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.heldMachine(role).Wait)
	return fired
}

func (r *podUpdateRig) wantPending(role claim.Role, when string) {
	r.t.Helper()
	if c := r.claimOf(role); c.State != supervise.StateLaunching {
		r.t.Fatalf("%s: the %s is %s, want its start pending as a launch", when, role, c.State)
	}
	if live := r.clock.liveOfKind(supervise.TimerRelaunch); live != 1 {
		r.t.Fatalf("%s: %d relaunches are armed, want the one try again of the same start", when, live)
	}
}

func TestALaunchWaitsToDisplaceItsSandboxWhileARecordedActOnItCannotBeSettled(t *testing.T) {
	t.Parallel()
	const launched = 2
	for _, tc := range []struct {
		name      string
		issue     string
		own       bool
		gen       uint64
		state     runtime.ActState
		readErr   error
		waits     bool
		stands    bool
		readsActs int
		nullStart bool
	}{
		{name: "an act whose outcome the runtime cannot say holds it", issue: podUpdateIssue, state: runtime.ActUncertain, waits: true, stands: true, readsActs: 1},
		{name: "an act the runtime cannot read holds it", issue: podUpdateIssue, readErr: errors.New("etcdserver: request timed out"), waits: true, stands: true, readsActs: 1},
		{name: "an act not made holds nothing, and its record stands", issue: podUpdateIssue, state: runtime.ActNotMade, stands: true, readsActs: 1},
		{name: "an act made holds nothing", issue: podUpdateIssue, state: runtime.ActMade, stands: true, readsActs: 1},
		{name: "an act on another issue's Sandbox holds nothing", issue: "LEGION-485", state: runtime.ActUncertain, stands: true},
		{name: "an act of this relaunch's first try holds nothing", issue: podUpdateIssue, own: true, gen: launched + 1, state: runtime.ActUncertain, stands: true},
		{name: "an act of this relaunch's later try holds nothing", issue: podUpdateIssue, own: true, gen: launched + 2, state: runtime.ActUncertain, stands: true},
		{name: "an act at the claim's last launch holds it", issue: podUpdateIssue, own: true, gen: launched, state: runtime.ActUncertain,
			waits: true, stands: true, readsActs: 1},
		{name: "a record of the claim with no generation is no start's own and holds it", issue: podUpdateIssue, own: true, state: runtime.ActUncertain,
			waits: true, stands: true, readsActs: 1},
		{name: "a record of the claim whose start is null is malformed and holds it", issue: podUpdateIssue, own: true, gen: launched + 1,
			nullStart: true, state: runtime.ActUncertain, waits: true, stands: true, readsActs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			by := claim.Token("")
			if tc.own {
				by = rig.tokens[claim.RoleImplementer]
			}
			rig.launchedAt(claim.RoleImplementer, launched)
			op := rig.recordAct(tc.issue, by, tc.gen, runtime.VolumeAct("uid-sandbox"))
			if tc.nullStart {
				rig.forget(op)
				op = rig.recordRaw(tc.issue, fmt.Sprintf(`{"claim":%q,"generation":%d,"start":null,"at":"2026-12-28T00:00:00Z"}`, by, tc.gen),
					runtime.VolumeAct("uid-sandbox"))
			}
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			launch.generation = launched + 2
			launch.set(func(l *displacementLaunch) { l.state, l.readErr = tc.state, tc.readErr })
			err := launch.ask(rig.ctx)
			if got := displacementWaits(err); got != tc.waits || (!tc.waits && err != nil) {
				t.Fatalf("the daemon answered %v, want a wait %t", err, tc.waits)
			}
			if got := rig.actStands(op); got != tc.stands {
				t.Fatalf("the record of the act stands %t after the answer, want %t", got, tc.stands)
			}
			if len(launch.read) != tc.readsActs {
				t.Fatalf("the daemon read %d acts %v, want %d", len(launch.read), launch.read, tc.readsActs)
			}
		})
	}
}

func TestALaunchGoesPastAnotherClaimsActOnItsSuspendedSandboxThatNoTryOfThatClaimSettles(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), heldStartRole(claim.RoleTester))
	tester := rig.claimOf(claim.RoleTester)
	op := rig.recordStartAct(podUpdateIssue, tester.Token, tester.Generation, &runtime.StartIdentity{Generation: tester.Generation, PlanTask: "the-tester's-task"},
		runtime.VolumeAct("uid-sandbox"))
	rig.rt.ScriptSuspendedOver(podUpdatePod)
	rig.rt.ScriptSandboxSuspended("uid-sandbox")
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	launch.set(func(l *displacementLaunch) { l.readsRT = true })
	err := rig.start(claim.RoleImplementer)
	launch.want(t, "over the tester's act on the suspended Sandbox, which only a launch settles while the tester tries no launch", 1, 1)
	if err != nil {
		t.Fatalf("the start answered %v, want it made", err)
	}
	if len(launch.read) != 1 || launch.read[0] != runtime.VolumeAct("uid-sandbox") {
		t.Fatalf("the daemon read the acts %v, want the tester's act read once", launch.read)
	}
	if !rig.actStands(op) {
		t.Fatal("the tester's record is gone, want it kept: the hold decides only whether the launch goes")
	}
}

func TestALaunchHeldByAnUnsettledActKeepsItsStartAndStartsOnceTheActSettles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
		settled runtime.ActState
		stands  bool
	}{
		{name: "an act not made lets the start go once, and its record stands", settled: runtime.ActNotMade, stands: true},
		{name: "an act made lets the start go once, and its record stands", settled: runtime.ActMade, stands: true},
		{name: "after a restart while the act stands", restart: true, settled: runtime.ActNotMade, stands: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			op := rig.recordAct(podUpdateIssue, "", 0, runtime.VolumeAct("uid-sandbox"))
			if tc.restart {
				rig = rig.restart()
			}
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)

			if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start answered %v, want it held as a wait", err)
			}
			launch.want(t, "while the act stands", 1, 0)
			if err := launch.lastAnswer(); !displacementWaits(err) {
				t.Fatalf("the daemon answered %v, want a wait", err)
			}
			rig.wantPending(claim.RoleImplementer, "while the act stands")

			launch.set(func(l *displacementLaunch) { l.readErr = errors.New("the reply of the act's read was lost") })
			if fired := rig.retry(claim.RoleImplementer); fired != 1 {
				t.Fatalf("%d relaunches fired, want the one try again", fired)
			}
			launch.want(t, "when the act's read is lost", 2, 0)
			rig.wantPending(claim.RoleImplementer, "when the act's read is lost")

			launch.set(func(l *displacementLaunch) { l.readErr = nil })
			rig.retry(claim.RoleImplementer)
			launch.want(t, "while the act still stands", 3, 0)
			rig.wantPending(claim.RoleImplementer, "while the act still stands")
			if !rig.actStands(op) {
				t.Fatal("the unsettled act's record is gone before it settled")
			}

			launch.set(func(l *displacementLaunch) { l.state = tc.settled })
			rig.retry(claim.RoleImplementer)
			launch.want(t, "once the act settled", 4, 1)
			if got := rig.actStands(op); got != tc.stands {
				t.Fatalf("the settled act's record stands %t, want %t", got, tc.stands)
			}
			for range 3 {
				rig.retry(claim.RoleImplementer)
			}
			launch.want(t, "after every armed relaunch fired again", 4, 1)
			if c := rig.claimOf(claim.RoleImplementer); c.State == supervise.StateQueued || c.State == supervise.StateFailed {
				t.Fatalf("after the act settled the implementer is %s, want its start made", c.State)
			}
		})
	}
}

func TestAnActRecordedAfterTheStartDecidedHoldsItsDisplacement(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	var op string
	launch.set(func(l *displacementLaunch) {
		l.beforeAsk = func(context.Context) {
			if op == "" {
				op = rig.recordAct(podUpdateIssue, "", 0, runtime.VolumeAct("uid-sandbox"))
			}
		}
	})
	if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the start answered %v, want it held as a wait", err)
	}
	launch.want(t, "with an act recorded between the decision and the displacement", 1, 0)
	rig.wantPending(claim.RoleImplementer, "with an act recorded between the decision and the displacement")
	if !rig.actStands(op) {
		t.Fatal("the act recorded during the launch is gone")
	}
}

func TestALaunchWaitsWhereItsSandboxIsNotTheObjectItDecidedOver(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	launch.set(func(l *displacementLaunch) {
		l.stands = errors.New("sandbox legion-legion-484 runs pod \"uid-pod-new\", not the pod \"uid-pod-old\" the launch decided over")
	})
	if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the start answered %v, want it held as a wait", err)
	}
	launch.want(t, "over a replaced pod", 1, 0)
	rig.wantPending(claim.RoleImplementer, "over a replaced pod")
	launch.set(func(l *displacementLaunch) { l.stands = nil })
	rig.retry(claim.RoleImplementer)
	launch.want(t, "once the next try decided over the pod that stands", 2, 1)
}

func TestALaunchWaitsToDisplaceALivePodWhileAnotherRoleWorksInIt(t *testing.T) {
	t.Parallel()
	t.Run("a turn", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), workingRole(claim.RoleTester))
		launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
		if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the start answered %v, want it held as a wait", err)
		}
		launch.want(t, "while the tester is in a turn", 1, 0)
		rig.wantPending(claim.RoleImplementer, "while the tester is in a turn")

		rig.handle(claim.RoleTester, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleTester]})
		rig.awaitClaim(claim.RoleTester, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
		rig.reportsNothingRunning(claim.RoleTester)
		rig.retry(claim.RoleImplementer)
		launch.want(t, "once the tester's turn ended with nothing running", 2, 1)
		for range 3 {
			rig.retry(claim.RoleImplementer)
		}
		launch.want(t, "after every armed relaunch fired again", 2, 1)
	})
	t.Run("background work", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.reportsBackgroundWork(claim.RoleTester, "bash")
		launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
		if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the start answered %v, want it held as a wait", err)
		}
		launch.want(t, "while the tester holds background work", 1, 0)
		rig.wantPending(claim.RoleImplementer, "while the tester holds background work")

		rig.reportsNothingRunning(claim.RoleTester)
		rig.retry(claim.RoleImplementer)
		launch.want(t, "once the tester reports nothing running", 2, 1)
	})
	t.Run("a pod that is not live", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), workingRole(claim.RoleTester))
		launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
		if err := rig.start(claim.RoleImplementer); err != nil {
			t.Fatalf("the start answered %v, want it made", err)
		}
		launch.want(t, "over a pod that is not live", 1, 1)
	})
	t.Run("an update round's decision", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), workingRole(claim.RoleTester))
		err := rig.s.displacementHolds(rig.ctx, runtime.Displacement{Claim: rig.tokens[claim.RoleImplementer], Issue: podUpdateIssue,
			PodUID: podUpdatePod, Live: true, Round: true,
			Read: func(context.Context, runtime.RecordedAct) (runtime.ActState, error) { return runtime.ActNotMade, nil }})
		if err != nil {
			t.Fatalf("the round's launch was answered %v, want it let go: the round keeps the pod while a role records a process in it", err)
		}
	})
}

func TestAStopWhileALaunchWaitsToDisplaceItsSandboxEndsItWithNoStart(t *testing.T) {
	t.Parallel()
	stops := []struct {
		name string
		stop func(token claim.Token) supervise.Event
	}{
		{name: "an operator's stop", stop: func(token claim.Token) supervise.Event {
			return supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}
		}},
		{name: "a project release's stop", stop: func(token claim.Token) supervise.Event {
			return supervise.RequestEnd{Claim: token, Reason: "the project release ends it", ProjectRelease: true}
		}},
	}
	holds := []struct {
		name  string
		roles []podUpdateRole
		live  bool
		hold  func(rig *podUpdateRig)
		lift  func(rig *podUpdateRig, launch *displacementLaunch)
	}{
		{name: "held by an unsettled act", roles: []podUpdateRole{heldStartRole(claim.RoleImplementer)},
			hold: func(rig *podUpdateRig) { rig.recordAct(podUpdateIssue, "", 0, runtime.VolumeAct("uid-sandbox")) },
			lift: func(_ *podUpdateRig, launch *displacementLaunch) {
				launch.set(func(l *displacementLaunch) { l.state = runtime.ActNotMade })
			}},
		{name: "held by another role's turn", roles: []podUpdateRole{heldStartRole(claim.RoleImplementer), workingRole(claim.RoleTester)}, live: true,
			hold: func(*podUpdateRig) {},
			lift: func(rig *podUpdateRig, _ *displacementLaunch) {
				rig.handle(claim.RoleTester, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleTester]})
				rig.awaitClaim(claim.RoleTester, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
				rig.reportsNothingRunning(claim.RoleTester)
			}},
	}
	for _, hold := range holds {
		for _, stop := range stops {
			t.Run(hold.name+", "+stop.name, func(t *testing.T) {
				t.Parallel()
				rig := newPodUpdateRig(t, hold.roles...)
				hold.hold(rig)
				launch := newDisplacementLaunch(rig, claim.RoleImplementer, hold.live)
				if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the start answered %v, want it held as a wait", err)
				}
				launch.want(t, "while it is held", 1, 0)
				rig.wantPending(claim.RoleImplementer, "while it is held")

				m := rig.heldMachine(claim.RoleImplementer)
				if err := m.Handle(rig.ctx, stop.stop(rig.tokens[claim.RoleImplementer])); err != nil {
					t.Fatalf("the %s: %v", stop.name, err)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
				hold.lift(rig, launch)
				for range 3 {
					rig.retry(claim.RoleImplementer)
				}
				asks, displaced := launch.counts()
				if displaced != 0 {
					t.Fatalf("after the %s the launch displaced the Sandbox %d times in %d asks, want none", stop.name, displaced, asks)
				}
				if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateQueued {
					t.Fatalf("after the %s the implementer is %s, want it queued with no start", stop.name, c.State)
				}
			})
		}
	}
}

func TestARetryAfterALostReplyIsNotHeldByTheActItsEarlierTryRecorded(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	var first runtime.SpawnSpec
	launch.set(func(l *displacementLaunch) {
		l.failTry = func(_ context.Context, spec runtime.SpawnSpec) error {
			if first.Generation != 0 {
				return nil
			}
			first = spec
			rig.recordAct(podUpdateIssue, rig.tokens[claim.RoleImplementer], spec.Generation, runtime.VolumeAct("uid-sandbox"))
			return errors.New("the reply of the Sandbox's suspension was lost")
		}
	})
	if err := rig.start(claim.RoleImplementer); err != nil {
		t.Fatalf("the start answered %v, want its retry made", err)
	}
	calls := rig.rt.CallsOf("Spawn")
	if len(calls) != 2 || calls[1].Spec.Generation != first.Generation+1 {
		t.Fatalf("the tries ran %d spawns, last %+v; want a second try at its own generation %d", len(calls), calls[len(calls)-1].Spec, first.Generation+1)
	}
	launch.want(t, "on the retry of the same start", 1, 1)
	if len(launch.read) != 0 {
		t.Fatalf("the retry read the acts %v, want its own earlier try's act unread", launch.read)
	}
}

func TestAnUnsettledActOfAnOlderStartOfTheClaimHoldsTheNewStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		gen  uint64
	}{
		{name: "an act at the claim's last launch, before this start", gen: 1},
		{name: "a record with no generation", gen: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			if seeded := rig.claimOf(claim.RoleImplementer).Generation; seeded != 1 {
				t.Fatalf("premise: the seeded implementer is at generation %d, want 1", seeded)
			}
			rig.launchedAt(claim.RoleImplementer, 1)
			op := rig.recordAct(podUpdateIssue, rig.tokens[claim.RoleImplementer], tc.gen, runtime.VolumeAct("uid-sandbox"))
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start answered %v, want it held as a wait", err)
			}
			launch.want(t, "over the older start's act", 1, 0)
			rig.wantPending(claim.RoleImplementer, "over the older start's act")
			if len(launch.read) != 1 || !rig.actStands(op) {
				t.Fatalf("the start read %v and the act stands %t, want the older act read once and kept", launch.read, rig.actStands(op))
			}
		})
	}
}

func TestTheEndOfAnotherRolesClaimReleasesTheHoldWithNoTimer(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.reportsBackgroundWork(claim.RoleTester, "bash")
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
	if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the start answered %v, want it held as a wait", err)
	}
	launch.want(t, "while the tester holds background work", 1, 0)

	tester := rig.heldMachine(claim.RoleTester)
	if err := tester.Handle(rig.ctx, supervise.RequestStop{Claim: rig.tokens[claim.RoleTester], By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("stop the tester: %v", err)
	}
	testwait.Returns(t, "the tester's decisions in flight to end", tester.Wait)
	rig.awaitClaim(claim.RoleTester, "its claim to run nothing", func(c supervise.Claim) bool { return c.RunsNothing() })
	rig.retry(claim.RoleImplementer)
	launch.want(t, "once the tester's claim ended, with no new report", 2, 1)
	for range 3 {
		rig.retry(claim.RoleImplementer)
	}
	launch.want(t, "after every armed relaunch fired again", 2, 1)
}

func TestAStopThatLandsWhileTheDaemonAnswersEndsTheLaunchWithNothingWritten(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	m := rig.heldMachine(claim.RoleImplementer)
	stopped := make(chan error, 1)
	launch.set(func(l *displacementLaunch) {
		l.state = runtime.ActNotMade
		l.takes = true
		l.beforeAsk = func(ctx context.Context) {
			go func() {
				stopped <- m.Handle(rig.ctx, supervise.RequestStop{Claim: rig.tokens[claim.RoleImplementer], By: supervise.AskedByOperator, Asked: true})
			}()
			<-ctx.Done()
		}
	})
	_ = m.Handle(rig.ctx, supervise.RequestSpawn{Claim: rig.tokens[claim.RoleImplementer]})
	if err := testwait.Receive(t, "the stop that landed during the ask", stopped); err != nil {
		t.Fatalf("the stop: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	for range 3 {
		rig.retry(claim.RoleImplementer)
	}
	launch.want(t, "with a stop that landed while the daemon answered", 1, 0)
	if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateQueued {
		t.Fatalf("after the stop the implementer is %s, want it queued with no start", c.State)
	}
	if took := launch.takenOps(); len(took) != 1 || rig.actStands(took[0]) {
		t.Fatalf("the cut try recorded takes %v, and the record stands %t; want its one take forgotten", took, len(took) == 1 && rig.actStands(took[0]))
	}
}

func TestTwoLaunchesThatEachWaitToDisplaceTheSamePodDoNotHoldEachOther(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	ask := func(role claim.Role) error {
		c := rig.claimOf(role)
		return rig.s.displacementHolds(rig.ctx, runtime.Displacement{Claim: c.Token, Issue: podUpdateIssue, Generation: c.Generation,
			PodUID: podUpdatePod, Live: true,
			Read: func(context.Context, runtime.RecordedAct) (runtime.ActState, error) { return runtime.ActNotMade, nil }})
	}
	if err := ask(claim.RoleImplementer); !displacementWaits(err) {
		t.Fatalf("the implementer's launch was answered %v, want a wait: the tester has sent no report since its last turn", err)
	}
	if err := ask(claim.RoleTester); err != nil {
		t.Fatalf("the tester's launch was answered %v, want it let go: the implementer's own launch waits to displace the same pod", err)
	}
}

func TestARestartKeepsEveryTryOfAStartItsOwnByTheStartTheClaimStores(t *testing.T) {
	t.Parallel()
	this := runtime.StartIdentity{Generation: 7, PlanTask: "the-task-of-this-start"}
	older := runtime.StartIdentity{Generation: 6, PlanTask: "the-task-of-this-start"}
	for _, tc := range []struct {
		name     string
		recorded *runtime.StartIdentity
		holds    bool
	}{
		{name: "an act of this start's earlier try", recorded: &this},
		{name: "an act of an older start of the claim", recorded: &older, holds: true},
		{name: "a record that names no start", holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateLaunching, contract: api.DaemonAPIVersion()})
			token := rig.tokens[claim.RoleImplementer]
			if _, err := rig.pool.Exec(rig.ctx, `update claims set start_generation = $1, start_plan_task = $2 where token = $3`,
				int64(this.Generation), this.PlanTask, string(token)); err != nil {
				t.Fatalf("store the start the implementer's unfinished launch carries out: %v", err)
			}
			op := rig.recordStartAct(podUpdateIssue, token, rig.claimOf(claim.RoleImplementer).Generation, tc.recorded, runtime.VolumeAct("uid-sandbox"))

			booted := rig.restart()
			launch := newDisplacementLaunch(booted, claim.RoleImplementer, false)
			booted.s.relaunchUnfinished([]claim.Token{token}, nil, true)
			testwait.Eventually(t, "the boot's relaunch to ask before it displaces the Sandbox", func() bool {
				asks, _ := launch.counts()
				return asks > 0
			})
			testwait.Returns(t, "the relaunched machine's decisions in flight to end", booted.heldMachine(claim.RoleImplementer).Wait)
			calls := append(booted.rt.CallsOf("Spawn"), booted.rt.CallsOf("Resume")...)
			if len(calls) == 0 || calls[0].Spec.Start != this {
				t.Fatalf("the boot's relaunch launched %+v, want it to carry the start the claim stores, %+v", calls, this)
			}
			if tc.holds {
				launch.want(t, "over the act", 1, 0)
				booted.wantPending(claim.RoleImplementer, "over the act")
				if !booted.actStands(op) {
					t.Fatal("the act's record is gone, want it kept while the act cannot be settled")
				}
				return
			}
			launch.want(t, "over its own earlier try's act", 1, 1)
			if len(launch.read) != 0 {
				t.Fatalf("the relaunch read the acts %v, want its own start's act unread", launch.read)
			}
		})
	}
}

func (r *podUpdateRig) launchedAt(role claim.Role, gen uint64) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `insert into claim_launches (claim, generation) values ($1, $2) on conflict do nothing`,
		string(r.tokens[role]), int64(gen)); err != nil {
		r.t.Fatalf("record the launch of the %s at generation %d: %v", role, gen, err)
	}
}

func stopsInTry(rig *podUpdateRig, launch *displacementLaunch, role claim.Role, actGen uint64, stop context.CancelFunc) (<-chan uint64, <-chan string) {
	tried, recorded := make(chan uint64, 1), make(chan string, 1)
	var once sync.Once
	launch.set(func(l *displacementLaunch) {
		l.failTry = func(ctx context.Context, spec runtime.SpawnSpec) error {
			first := false
			once.Do(func() { first = true })
			if !first {
				return errors.New("a second try of the daemon that stopped")
			}
			gen := cmp.Or(actGen, spec.Generation)
			recorded <- rig.recordAct(podUpdateIssue, rig.tokens[role], gen, runtime.VolumeAct("uid-sandbox"))
			tried <- spec.Generation
			stop()
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-time.After(5 * time.Second):
				return errors.New("the try's context did not end with the daemon's")
			}
		}
	})
	return tried, recorded
}

func TestABootRelaunchOfALaunchWithNoStoredStartOwnsTheActsAboveTheClaimsLastLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		role    podUpdateRole
		trigger func(ctx context.Context, rig *podUpdateRig, m *supervise.Machine) error
		atLast  bool
	}{
		{name: "a death's relaunch", role: readyWorker(claim.RoleImplementer), trigger: endsProcess},
		{name: "a death's relaunch over an act at the claim's last launch", role: readyWorker(claim.RoleImplementer), trigger: endsProcess, atLast: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, tc.role)
			last := rig.claimOf(claim.RoleImplementer).Generation
			if last > 0 {
				rig.launchedAt(claim.RoleImplementer, last)
			}
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			var actGen uint64
			if tc.atLast {
				actGen = last
			}
			ctx, stop := context.WithCancel(rig.ctx)
			defer stop()
			tried, recorded := stopsInTry(rig, launch, claim.RoleImplementer, actGen, stop)
			m := rig.heldMachine(claim.RoleImplementer)
			ended := make(chan error, 1)
			go func() { ended <- tc.trigger(ctx, rig, m) }()
			tryGen := testwait.Receive(t, "the previous daemon's try of the relaunch", tried)
			op := testwait.Receive(t, "the act the try recorded", recorded)
			testwait.Receive(t, "the previous daemon's decision to end with its context", ended)
			if tryGen != last+1 {
				t.Fatalf("premise: the previous daemon's try ran at generation %d, want %d, past the last launch", tryGen, last+1)
			}
			if tries := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); tries != 1 {
				t.Fatalf("premise: the previous daemon made %d tries, want the one that stopped", tries)
			}

			booted := rig.restart()
			relaunch := newDisplacementLaunch(booted, claim.RoleImplementer, false)
			booted.s.relaunchUnfinished([]claim.Token{booted.tokens[claim.RoleImplementer]}, nil, true)
			testwait.Eventually(t, "the boot's relaunch to ask before it displaces the Sandbox", func() bool {
				asks, _ := relaunch.counts()
				return asks > 0
			})
			testwait.Returns(t, "the relaunched machine's decisions in flight to end", booted.heldMachine(claim.RoleImplementer).Wait)
			calls := append(booted.rt.CallsOf("Spawn"), booted.rt.CallsOf("Resume")...)
			if len(calls) == 0 || calls[0].Spec.Generation != last+2 || !calls[0].Spec.Start.IsZero() {
				t.Fatalf("the boot's relaunch launched %+v, want a try at generation %d with no stored start", calls, last+2)
			}
			if tc.atLast {
				relaunch.want(t, "over the last launch's act", 1, 0)
				booted.wantPending(claim.RoleImplementer, "over the last launch's act")
				if !booted.actStands(op) {
					t.Fatal("the act's record is gone, want it kept while the act cannot be settled")
				}
				return
			}
			relaunch.want(t, "over its own earlier try's act", 1, 1)
			if len(relaunch.read) != 0 {
				t.Fatalf("the relaunch read the acts %v, want its own earlier try's act unread", relaunch.read)
			}
		})
	}
}

func endsProcess(ctx context.Context, rig *podUpdateRig, m *supervise.Machine) error {
	return m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *m.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
}

func TestAnActOfATryThatLaunchedHoldsTheNextLaunchUntilItSettles(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	rig.launchedAt(claim.RoleImplementer, 3)
	op := rig.recordAct(podUpdateIssue, rig.tokens[claim.RoleImplementer], 3, runtime.VolumeAct("uid-sandbox"))
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	launch.generation = 4
	if err := launch.ask(rig.ctx); !displacementWaits(err) {
		t.Fatalf("while the launched try's act cannot be settled the daemon answered %v, want a wait", err)
	}
	launch.set(func(l *displacementLaunch) { l.state = runtime.ActMade })
	if err := launch.ask(rig.ctx); err != nil {
		t.Fatalf("once the launched try's act was made the daemon answered %v, want the launch let go", err)
	}
	if !rig.actStands(op) {
		t.Fatal("the made act's record is gone, want it kept for the finish that takes it")
	}
	launch.want(t, "over the launched try's act", 2, 1)
}

func TestATrysBoundThatRunsOutWhileTheDaemonAnswersIsALostTry(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	launch.set(func(l *displacementLaunch) {
		l.takes = true
		l.bound = func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Now())
		}
	})
	if err := rig.start(claim.RoleImplementer); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the start answered %v, want it held as a wait", err)
	}
	launch.want(t, "with the try's bound run out", 1, 0)
	if err := launch.lastAnswer(); !displacementWaits(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the daemon answered %v, want a wait that names the bound that ran out", err)
	}
	rig.wantPending(claim.RoleImplementer, "after the try's bound ran out")
	if c := rig.claimOf(claim.RoleImplementer); c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the lost try charged %d launch failures, want none", c.Budgets.LaunchFailures)
	}
	if took := launch.takenOps(); len(took) != 1 || rig.actStands(took[0]) {
		t.Fatalf("the lost try recorded takes %v; want its one take forgotten", took)
	}
}

func TestATryCutAfterTheDaemonLetItGoKeepsTheRecordOfItsTake(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
	launch.set(func(l *displacementLaunch) { l.takes = true })
	launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
	ctx, cut := context.WithCancelCause(rig.ctx)
	defer cut(nil)
	if err := launch.ask(ctx); err != nil {
		t.Fatalf("the daemon answered %v, want the launch let go", err)
	}
	cut(supervise.ErrStartStopped)
	if took := launch.takenOps(); len(took) != 1 || !rig.actStands(took[0]) {
		t.Fatalf("the try recorded takes %v; want its one take's record standing after a cut that came after the daemon let it go", took)
	}
}

func TestARoundsLaunchOverItsOwnRoundsRecordIsNotHeldAndTheRoundEnds(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	token := rig.tokens[claim.RoleImplementer]
	if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, token, podUpdatePod, roundTestRepository); err != nil || !ends {
		t.Fatalf("premise: the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("premise: the store holds %d records once the launch's reading answered, want the round's", records)
	}
	var read []runtime.RecordedAct
	err := rig.s.displacementHolds(rig.ctx, runtime.Displacement{Claim: token, Issue: podUpdateIssue,
		Generation: rig.claimOf(claim.RoleImplementer).Generation, PodUID: podUpdatePod, Live: true, Round: true,
		Read: func(_ context.Context, act runtime.RecordedAct) (runtime.ActState, error) {
			read = append(read, act)
			return runtime.ActUncertain, errors.New("etcdserver: request timed out")
		}})
	if err != nil {
		t.Fatalf("the round's launch over its own round's record was answered %v, want it let go", err)
	}
	if len(read) != 0 {
		t.Fatalf("the daemon read the acts %v, want the round's own record unread", read)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records after the answer, want the round's record standing", records)
	}
	rig.awaitSwept(claim.RoleImplementer, "its round to end as the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending replacements after the round ended = %d, want none", records)
	}
}

func TestATaskForAnotherRoleOfThePodWaitsOnceTheDaemonLetsTheLaunchGo(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.reportsNothingRunning(claim.RoleTester)
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
	launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
	if err := launch.ask(rig.ctx); err != nil {
		t.Fatalf("the daemon answered %v, want the launch let go: the tester reports nothing running", err)
	}
	conn := rig.workers[claim.RoleTester]
	before := len(conn.Prompts())
	rig.handle(claim.RoleTester, supervise.RequestDeliver{Claim: rig.tokens[claim.RoleTester], ID: "outbox:after-the-answer", Task: "Test the change."})
	rig.settle(claim.RoleTester)
	if sent := len(conn.Prompts()) - before; sent != 0 {
		t.Fatalf("the tester was sent %d tasks after the daemon let the launch go, want none while the launch displaces its pod", sent)
	}
	if c := rig.claimOf(claim.RoleTester); c.State == supervise.StateWorking {
		t.Fatal("the tester entered a turn in the pod the launch was let go to end")
	}
}

type markingHoldStore struct {
	supervise.Store
	mark func()
}

func (s *markingHoldStore) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	held, err := s.Store.HoldPodReplacement(ctx, token, round, opened, hold)
	s.mark()
	return held, err
}

func TestAProjectReleaseThatMarksWhileTheDaemonAnswersLeavesNoRecordOfTheTryAndNoSiblingHold(t *testing.T) {
	t.Parallel()
	release := &projectRelease{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		return &markingHoldStore{Store: st, mark: func() { release.mark() }}
	}}, heldStartRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.s.plan.release = release
	rig.reportsNothingRunning(claim.RoleTester)
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
	launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
	launch.set(func(l *displacementLaunch) { l.takes = true })
	err := launch.ask(rig.ctx)
	if !errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatalf("the daemon answered %v, want the project release's refusal: the release marked while the daemon held the tester, and no refusal may come after a go", err)
	}
	if !release.held() {
		t.Fatal("premise: the release did not mark while the daemon answered")
	}
	took := launch.takenOps()
	if len(took) != 1 || rig.actStands(took[0]) {
		t.Fatalf("the record of what the refused try would take (%v) stands, want it forgotten", took)
	}
	rig.settleAll()
	if hold := rig.claimOf(claim.RoleTester).PodReplacement; hold != (supervise.PodReplacementHold{}) {
		t.Fatalf("the tester keeps the hold %+v of the refused launch, want it released", hold)
	}
	if c, found, err := rig.st.ReadClaim(rig.ctx, rig.tokens[claim.RoleTester]); err != nil || !found || c.PodReplacement != (supervise.PodReplacementHold{}) {
		t.Fatalf("the store keeps the tester's hold %+v of the refused launch (found %t, %v), want it released", c.PodReplacement, found, err)
	}
}

func TestAWaitingLaunchReleasesTheSiblingWhoseHoldFailed(t *testing.T) {
	t.Parallel()
	for _, committed := range []bool{false, true} {
		name := "the store wrote nothing"
		if committed {
			name = "the store wrote the hold and its answer was lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fault := &preparationAckStore{prepare: true, committed: committed}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
				fault.Store = st
				return fault
			}}, heldStartRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.reportsNothingRunning(claim.RoleTester)
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
			launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
			err := launch.ask(rig.ctx)
			if !displacementWaits(err) || !strings.Contains(err.Error(), errPreparationAck.Error()) {
				t.Fatalf("the daemon answered %v, want a wait that names the tester's failed hold", err)
			}
			rig.settleAll()
			if hold := rig.claimOf(claim.RoleTester).PodReplacement; hold != (supervise.PodReplacementHold{}) {
				t.Fatalf("the tester keeps the hold %+v that failed, want it released with the launch's wait", hold)
			}
			if c, found, err := rig.st.ReadClaim(rig.ctx, rig.tokens[claim.RoleTester]); err != nil || !found || c.PodReplacement != (supervise.PodReplacementHold{}) {
				t.Fatalf("the store keeps the tester's hold %+v that failed (found %t, %v), want it released", c.PodReplacement, found, err)
			}
		})
	}
}

func TestATurnAnotherRoleStartsByItselfAfterTheDaemonLetsTheLaunchGoIsNotCut(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.reportsNothingRunning(claim.RoleTester)
	tester := rig.heldMachine(claim.RoleTester)
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
	launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
	starts := 0
	ownTurn := func(ctx context.Context) bool {
		if !tester.AskTurn(tester.Claim(), "envoy:own-turn") {
			return false
		}
		starts++
		if err := tester.Handle(ctx, supervise.StreamTurnStart{Claim: rig.tokens[claim.RoleTester]}); err != nil {
			t.Errorf("the tester's own turn start: %v", err)
		}
		testwait.Returns(t, "the tester's decisions in flight to end", tester.Wait)
		return true
	}
	var atAct supervise.Claim
	var letAtAct bool
	launch.set(func(l *displacementLaunch) {
		l.afterGo = func(ctx context.Context) {
			letAtAct = ownTurn(ctx)
			testwait.Returns(t, "the tester's decisions in flight to end", tester.Wait)
			atAct = tester.Claim()
		}
	})
	if err := launch.ask(rig.ctx); err != nil {
		t.Fatalf("the daemon answered %v, want the launch let go: the tester reports nothing running", err)
	}
	launch.want(t, "over the live pod", 1, 1)
	if atAct.Locator == nil {
		t.Fatalf("premise: at the act the tester records no process (state %s)", atAct.State)
	}
	relaunched := fake.NewConn()
	rig.conns.Register(rig.tokens[claim.RoleTester], relaunched)
	rig.workers[claim.RoleTester] = relaunched
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(rig.tokens[claim.RoleTester], podUpdateIssue, podUpdateReplacementPod)})
	if err := tester.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *atAct.Locator, Kind: runtime.Gone, Displaced: true, At: time.Now()}}); err != nil {
		t.Fatalf("the displaced end of the tester's process: %v", err)
	}
	testwait.Returns(t, "the tester's decisions in flight to end", tester.Wait)
	after := rig.claimOf(claim.RoleTester)
	owed := "none"
	if p := after.Pending; p != nil {
		owed = fmt.Sprintf("%s (a relaunch task: %t)", p.ID, p.Relaunch())
	}
	t.Logf("after the displaced end the tester is %s at generation %d, owed delivery %s, ended work %+v", after.State, after.Generation, owed, after.EndedWork)
	if atAct.State == supervise.StateWorking || after.EndedWork.Turn {
		t.Errorf("the act ended the pod while the tester's own turn ran (the tester was %s at the act), and the claim records the turn as ended work (turn %t, displaced %t, cause %q): the turn was neither refused before it began nor carried to an outcome",
			atAct.State, after.EndedWork.Turn, after.EndedWork.Displaced, after.EndedWork.Cause)
	}
	rig.registerInto(claim.RoleTester, podUpdateReplacementPod)
	letAfter := ownTurn(rig.ctx)
	final := rig.claimOf(claim.RoleTester)
	if letAtAct || !letAfter || starts != 1 || final.State != supervise.StateWorking || podOf(final.Locator) != podUpdateReplacementPod {
		t.Errorf("the tester's own turn was let start %t at the act and %t after the relaunch, %d starts in all, and the tester is %s in pod %s; want it refused before the act, then started once in the relaunched pod",
			letAtAct, letAfter, starts, final.State, podOf(final.Locator))
	}
}
