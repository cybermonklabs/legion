package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func holdsNotice(notices []record.Notice, kind record.NoticeKind, role claim.Role) bool {
	return slices.ContainsFunc(notices, func(notice record.Notice) bool { return notice.Kind == kind && notice.Role == role })
}

// This test fails on main and is kept failing on purpose.
// It fails at "the supervisor holds no planner claim": the test expects a
// planner to run in the child's planning phase, so it never reaches the architect retry it is
// named for.
// Since dispatch://INFRA-3570, admission marks a first-phase child in_progress and leaves it in
// the admitted phase; nothing moves it to planning. Do not make this test pass by seeding plan rows
// that move the child to planning: it would then test the old admission path, not a child that the
// task workflow runs. dispatch://INFRA-10356 holds the open product question; INFRA-9179 the rig.
func TestAFailedSubArchitectIsRetriedWithFreshBudgetsAtTheChildsNextPhaseStart(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	booted := machine.Claim()
	if booted.State != supervise.StateReady || booted.Session != "ses-child-architect" || booted.Locator == nil {
		t.Fatalf("the child's architect after its boot = %+v, want it ready on the session it registered", booted)
	}

	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	if err := machine.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *booted.Locator, Kind: runtime.Gone, At: time.Now()}}); err == nil {
		t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
	failed := machine.Claim()
	if failed.State != supervise.StateFailed || failed.Budgets.LaunchFailures == 0 || failed.Session != booted.Session || failed.SessionFile != booted.SessionFile {
		t.Fatalf("the child's architect after its relaunches ran out = %+v, want it failed with launch failures counted and its session kept", failed)
	}
	rig.drain()
	if root := rig.noticesTo(doorRoot); !holdsNotice(root, "worker-died", claim.RoleArchitect) {
		t.Fatalf("the root's architect was published %+v, want the worker-died of the child's architect", root)
	}
	if child := rig.noticesTo(doorChild); holdsNotice(child, "worker-died", claim.RoleArchitect) {
		t.Fatalf("the child's own failed architect was published %+v, want its worker-died to go to the architect above it", child)
	}

	rig.apply("planner-session-lost", intake.SessionLost{Issue: doorChild, Role: claim.RolePlanner, Detail: "the session file is gone"})
	if starts := rig.architectStarts(doorChild); starts != 0 {
		t.Fatalf("the child holds %d architect starts before its next phase start, want none: no notice of the child revives its architect; the workflow does at the child's next phase start, and an operator's retry can", starts)
	}
	rig.drain()
	if root := rig.noticesTo(doorRoot); !holdsNotice(root, "session-lost", claim.RolePlanner) {
		t.Fatalf("the root's architect was published %+v, want the child's later notice while its architect is down", root)
	}
	if child := rig.noticesTo(doorChild); holdsNotice(child, "session-lost", claim.RolePlanner) {
		t.Fatalf("the child's own failed architect was published %+v, want the child's later notice to go above it", child)
	}
	if again := machine.Claim(); again.State != supervise.StateFailed {
		t.Fatalf("the child's architect before its child's next phase start = %s, want still failed", again.State)
	}

	rig.sup.deps.Clock.(*hourClock).pass(time.Hour)
	called := len(rig.rt.Calls())
	child := readIssue(t, rig.pool, doorChild)
	rig.complete("planned", intake.HandoffComplete{Issue: doorChild, Role: claim.RolePlanner, Claim: mustClaimToken(t, doorChild, claim.RolePlanner),
		Generation: child.Generation, Summary: "the plan", HandoffRecord: "plan-1", HandoffVersion: 1})
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Implementing {
		t.Fatalf("the child = %s after its planner's completion, want implementing", got.Phase)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's move into implementing queued %d architect starts, want one", starts)
	}
	rig.drain()
	if again := rig.machine(doorChild, claim.RoleArchitect); again != machine {
		t.Fatal("the child's next phase start made its architect a new claim, want the claim that failed")
	}
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != booted.SessionFile {
		t.Fatalf("the child's next phase start launched its architect %+v, want one resume of the session file %s", launches, booted.SessionFile)
	}
	retried := machine.Claim()
	if retried.State == supervise.StateFailed || retried.Budgets != (supervise.Budgets{}) || retried.Session != booted.Session ||
		retried.SessionFile != booted.SessionFile || retried.Failure != "" {
		t.Fatalf("the child's architect after its child's next phase start = %+v, want it relaunched on its session %s with fresh budgets and no failure",
			retried, booted.Session)
	}

	rig.boot(doorChild, claim.RoleArchitect, booted.Session)
	rig.drain()
	if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the child's architect after its relaunch's boot = %s with budgets %+v, want ready with fresh budgets", ready.State, ready.Budgets)
	}
}

func TestFailedMergerNotifiesTheTasksOwnArchitect(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.put(rig.member(doorChild, doorRoot, phase.Merging, "merging", "V"))
	holdSlot(t, rig.pool, doorChild)
	architectClaim(t, rig.sup, doorChild, supervise.StateWorking)
	failed := supervise.Claim{Token: mustClaimToken(t, doorChild, claim.RoleMerger), Project: "legion",
		Issue: doorChild, Tree: doorRoot, Role: claim.RoleMerger, Generation: 1, State: supervise.StateFailed,
		FailureCause: supervise.CauseNeverRegistered, Failure: "the merger did not register"}
	workflow := workflowRuntime{pool: rig.pool, handlers: rig.handlers}
	if err := workflow.applyTerminal(rig.ctx, failed, failed.State); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	child, parent := rig.noticesTo(doorChild), rig.noticesTo(doorRoot)
	if !holdsNotice(child, "worker-died", claim.RoleMerger) ||
		holdsNotice(parent, "worker-died", claim.RoleMerger) {
		t.Fatalf("merger failure notices to the child's architect = %+v, parent's = %+v; want the child's own architect alone", child, parent)
	}
}

const childRetrySession = "ses-child-architect"
const childRetryRefusal = "the pod did not start"

func TestAFailedChildArchitectQueuesARetryWhenATreeClosedByEarlierDispatchReopens(t *testing.T) {
	t.Parallel()
	rig, clock := baselineLateEndRig(t)
	machine := admitChildForArchitectRetry(rig)
	child := readIssue(t, rig.pool, doorChild)
	closeRefusedOverTheOpenChild(rig)
	machine.OnDurableState(nil)
	failChildArchitect(rig, machine, clock.Now())
	failed := machine.Claim()
	machine.OnDurableState(rig.sup.durableState)
	closeRootOverItsOpenChildAsAnEarlierDispatchDid(rig)

	rig.sup.durableState(failed, supervise.StateFailed)
	if starts := childArchitectStartsIn(rig, child.Generation); len(starts) != 0 {
		t.Fatalf("the failure while the tree lingers queued %+v, want no architect start", starts)
	}

	fillSlotsWithOtherTrees(rig)
	rig.apply("root-todo", rootMoved(rig, doorRoot, "root", "U", "todo"))
	wantSlot(rig, doorRoot, false)
	if root := readIssue(t, rig.pool, doorRoot); root.Lingers() || !root.MembersOwed {
		t.Fatalf("the reopened root = %+v, want its member return still owed while promotion waits for a slot", root)
	}
	if starts := childArchitectStartsIn(rig, child.Generation); len(starts) != 0 {
		t.Fatalf("the reopened tree queued %+v before its gate opened", starts)
	}
	registerReopenedRootGate(rig)
	wantSlot(rig, doorRoot, false)
	var pendingEnd int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session' and payload->>'role' = 'architect'`, doorChild).Scan(&pendingEnd); err != nil || pendingEnd != 1 {
		t.Fatalf("the reopened tree has %d queued ends for the child's architect (%v), want one", pendingEnd, err)
	}
	if drained, _ := rig.runner.drain(rig.ctx, doorChild, record.LaneKinds(record.LaneLifecycle)); !drained {
		t.Fatal("the child's lifecycle outbox did not settle the linger's delayed end")
	}
	rig.settle()
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session' and payload->>'role' = 'architect'`, doorChild).Scan(&pendingEnd); err != nil || pendingEnd != 0 {
		t.Fatalf("the reopened tree still has %d queued ends for the child's architect (%v), want none", pendingEnd, err)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Generation != child.Generation || got.StoppedBy != "" {
		t.Fatalf("the child after reopening its tree = %+v, want the original generation %d without a stop", got, child.Generation)
	}
	starts := childArchitectStartsIn(rig, child.Generation)
	if len(starts) != 1 {
		t.Fatalf("the reopened tree queued %+v, want one retry of launch %d", starts, failed.Generation)
	}
}

func admitChildForArchitectRetry(rig *childArchitectRig) *supervise.Machine {
	rig.t.Helper()
	_, release, found, err := rig.sup.MachineOf(rig.ctx, mustClaimToken(rig.t, doorRoot, claim.RoleArchitect))
	if err != nil || !found {
		rig.t.Fatalf("load the running parent architect: found=%v, error=%v", found, err)
	}
	rig.t.Cleanup(release)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	wantChildStillInNativeAdmission(rig)
	machine := rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
	rig.drain()
	return machine
}

func wantChildStillInNativeAdmission(rig *childArchitectRig) {
	rig.t.Helper()
	child := readIssue(rig.t, rig.pool, doorChild)
	if child == nil || child.Status != "in_progress" || child.Phase != phase.Admitted ||
		child.ChildrenWait != nil || child.ChildrenWaitedAt != nil {
		rig.t.Fatalf("the task-native child = %+v, want it in progress without entering a retained child wait", child)
	}
}

func failChildArchitect(rig *childArchitectRig, machine *supervise.Machine, at time.Time) (supervise.Claim, int) {
	rig.t.Helper()
	before := machine.Claim()
	if before.State != supervise.StateReady || before.Session != childRetrySession || before.Locator == nil {
		rig.t.Fatalf("the child's architect after registration = %+v, want it ready on its registered session", before)
	}
	calls := len(rig.rt.Calls())
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New(childRetryRefusal)})
	err := machine.Handle(rig.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: *before.Locator, Kind: runtime.Gone, At: at},
	})
	if err == nil {
		rig.t.Fatal("the relaunch whose runtime refused it answered nil, want the refusal")
	}
	testwait.Returns(rig.t, "the architect's terminal failure to settle", machine.Wait)
	failed := machine.Claim()
	if failed.State != supervise.StateFailed || failed.Budgets.LaunchFailures == 0 ||
		len(failed.LaunchFailureTimes) != 2 || failed.Session != before.Session || failed.SessionFile != before.SessionFile {
		rig.t.Fatalf("the child's architect after the process died and its relaunch failed = %+v, want the launch budget spent and its session kept", failed)
	}
	if got := launchesSince(rig.rt, before.Token, calls); len(got) != 1 || got[0].Method != "Resume" {
		rig.t.Fatalf("the architect's process death reached the runtime with %+v, want the one refused resume", got)
	}
	return before, len(rig.rt.Calls())
}

func baselineLateEndRig(t *testing.T) (*childArchitectRig, *baselineLateEndClock) {
	rig := newTaskNativeChildArchitectRig(t)
	clock := &baselineLateEndClock{microClock()}
	rig.sup.deps.Clock = clock
	return rig, clock
}

type baselineLateEndClock struct{ *heldClock }

func (c *baselineLateEndClock) AfterFuncKind(kind supervise.TimerKind, delay time.Duration, f func()) supervise.Cancel {
	return c.AtKind(kind, c.Now().Add(delay), f)
}

