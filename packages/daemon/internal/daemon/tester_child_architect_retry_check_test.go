package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Tester checks for INFRA-10356 at 8efb648f. Not for merge.

func testerWireRetryHolds(rig *childArchitectRig) {
	rig.sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
		return childArchitectRetryHolds(ctx, rig.sup.store, c, generation)
	}
}

func testerIdleChildPlanner(rig *childArchitectRig, at time.Time) childTaskPlanner {
	rig.t.Helper()
	token := mustClaimToken(rig.t, doorChild, claim.RolePlanner)
	locator, err := rig.rt.Spawn(rig.ctx, runtime.SpawnSpec{
		Claim: token, Tree: doorChild, Issue: doorChild, Role: claim.RolePlanner, Generation: 1, TaskScope: true,
	})
	if err != nil {
		rig.t.Fatalf("launch the child task's planner: %v", err)
	}
	ended := at.Truncate(time.Microsecond)
	if _, err := rig.sup.deps.Store.PutClaim(rig.ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: doorChild, Issue: doorChild, Role: claim.RolePlanner,
		State: supervise.StateIdle, Generation: 1, Session: "ses-child-planner", Locator: &locator,
		LastTurnStart: ended.Add(-time.Minute), LastTurnEnd: ended,
	}); err != nil {
		rig.t.Fatalf("record the planner idle between turns in the child's own tree: %v", err)
	}
	machine, unpin, found, err := rig.sup.MachineOf(rig.ctx, token)
	if err != nil || !found {
		rig.t.Fatalf("load the child task's planner: found %t, %v", found, err)
	}
	rig.t.Cleanup(unpin)
	return childTaskPlanner{rig: rig, token: token, locator: locator, turn: ended, machine: machine, calls: len(rig.rt.Calls())}
}

func (p childTaskPlanner) testerWantStillRunning(after string) {
	p.rig.t.Helper()
	testwait.Returns(p.rig.t, "the planner's decisions after "+after, p.machine.Wait)
	got := p.machine.Claim()
	ended := got.State == supervise.StateQueued || got.State == supervise.StateFailed || got.State == supervise.StateLaunching
	if ended || got.Locator == nil || got.Locator.Incarnation != p.locator.Incarnation || got.Generation != 1 ||
		got.Session != "ses-child-planner" || got.Tree != doorChild || got.StopHolds() || !got.ProcessEndedAt().IsZero() {
		p.rig.t.Fatalf("the planner after %s = %+v, want the same process and session still running, not ended or marked to stop", after, got)
	}
	for _, call := range p.rig.rt.Calls()[p.calls:] {
		if call.Method == "Stop" && call.Locator.Claim == p.token || call.Method == "Release" && call.Released.Claim == p.token ||
			(call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == p.token {
			p.rig.t.Fatalf("%s reached the planner's process with %s: %+v", after, call.Method, call)
		}
	}
	p.rig.t.Logf("the planner after %s is %s on incarnation %s", after, got.State, got.Locator.Incarnation)
}

func testerArchitectFailureNotices(rig *childArchitectRig) []record.Notice {
	rig.t.Helper()
	var failures []record.Notice
	for _, notice := range rig.noticesTo(doorRoot) {
		if notice.Kind == "worker-died" && notice.Role == claim.RoleArchitect {
			failures = append(failures, notice)
		}
	}
	return failures
}

func testerFailRetriedArchitect(rig *childArchitectRig, machine *supervise.Machine, at time.Time) (supervise.Claim, int) {
	rig.t.Helper()
	before := machine.Claim()
	if before.State != supervise.StateReady || before.Session != childRetrySession || before.Locator == nil {
		rig.t.Fatalf("the retried architect before its second failure = %+v, want it ready on its session", before)
	}
	calls := len(rig.rt.Calls())
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New(childRetryRefusal)})
	err := machine.Handle(rig.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: *before.Locator, Kind: runtime.Gone, At: at},
	})
	if err == nil {
		rig.t.Fatal("the second relaunch whose runtime refused it answered nil, want the refusal")
	}
	testwait.Returns(rig.t, "the architect's second terminal failure to settle", machine.Wait)
	failed := machine.Claim()
	if failed.State != supervise.StateFailed || failed.Budgets.LaunchFailures == 0 ||
		failed.Session != before.Session || failed.SessionFile != before.SessionFile {
		rig.t.Fatalf("the retried architect after its process died and its relaunch failed = %+v, want it failed on its kept session", failed)
	}
	if got := launchesSince(rig.rt, before.Token, calls); len(got) != 1 || got[0].Method != "Resume" {
		rig.t.Fatalf("the second process death reached the runtime with %+v, want the one refused resume", got)
	}
	return failed, len(rig.rt.Calls())
}

func testerParkChild(rig *childArchitectRig) {
	rig.t.Helper()
	backlog := rig.board.revision(doorChild) + 1
	rig.apply("owner-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: backlog, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: "ses-root-architect", StatusChanged: true, ManagingParentPark: true})
	rig.drain()
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase != phase.Done || got.Status != "backlog" {
		rig.t.Fatalf("premise: the child after its owning architect's backlog = %s, %s; want it out of the workflow, done and in backlog", got.Phase, got.Status)
	}
}

// Planner continuity with the planner between turns: a cross-tree stop of an idle planner is not
// refused with ErrInTurn, so this catches the stop at the planner itself.
func TestTesterCheckARetryLeavesTheChildsIdlePlannerRunning(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	clock := &childArchitectRetryClock{microClock()}
	rig.sup.deps.Clock = clock
	testerWireRetryHolds(rig)
	machine := admitChildForArchitectRetry(rig)
	planner := testerIdleChildPlanner(rig, clock.Now())
	before, calls := failChildArchitect(rig, machine, clock.Now())
	due := clock.Now().Add(time.Hour)

	rig.drain()
	wantChildArchitectFailureNotice(rig)
	planner.testerWantStillRunning("the architect's failure")

	drainChildArchitectRetry(rig, clock, due.Add(-time.Microsecond))
	wantNoChildArchitectLaunch(rig, before.Token, calls)
	planner.testerWantStillRunning("the wait for the architect's retry")

	drainChildArchitectRetry(rig, clock, due.Add(time.Minute))
	planner.testerWantStillRunning("the architect's retry")
	wantChildArchitectResume(rig, before, calls)
	rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
	rig.drain()
	if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Session != before.Session {
		t.Fatalf("the child's architect after its retry registered is %s on session %q, want ready on %q", ready.State, ready.Session, before.Session)
	}
	planner.testerWantStillRunning("the retried architect's registration")
}

// R49 "Architects do not exhaust while the issue runs" and R62 "Repeated child architect failure
// goes only to its current parent": the retried architect fails again through the real machine.
func TestTesterCheckAChildArchitectWhoseRetryFailsAgainIsRetriedAgain(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	clock := &childArchitectRetryClock{microClock()}
	rig.sup.deps.Clock = clock
	testerWireRetryHolds(rig)
	machine := admitChildForArchitectRetry(rig)
	before, calls := failChildArchitect(rig, machine, clock.Now())
	first := machine.Claim()
	due := clock.Now().Add(time.Hour)
	rig.drain()
	wantChildArchitectFailureNotice(rig)
	drainChildArchitectRetry(rig, clock, due.Add(time.Minute))
	wantChildArchitectResume(rig, before, calls)
	rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
	rig.drain()

	second, calls := testerFailRetriedArchitect(rig, machine, clock.Now())
	due = clock.Now().Add(time.Hour)
	rig.drain()
	if second.Generation == first.Generation {
		t.Fatalf("the second failure is at launch %d, the first failure's launch, want a later launch", second.Generation)
	}
	starts := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect)
	retries := 0
	for _, start := range starts {
		if start.request.RetryFailedLaunch != nil && *start.request.RetryFailedLaunch == second.Generation {
			retries++
		}
	}
	if retries != 1 {
		t.Fatalf("the second failure (launch %d) queued %d retries of its launch, want one; architect starts %+v", second.Generation, retries, starts)
	}
	if failures := testerArchitectFailureNotices(rig); len(failures) != 2 {
		t.Errorf("after two failures the parent's architect received %d architect failure notices, want two: %+v", len(failures), failures)
	}
	if child := rig.noticesTo(doorChild); holdsNotice(child, "worker-died", claim.RoleArchitect) {
		t.Errorf("the child's failed architect received its own failure notice: %+v", child)
	}

	drainChildArchitectRetry(rig, clock, due.Add(-time.Microsecond))
	wantNoChildArchitectLaunch(rig, before.Token, calls)
	drainChildArchitectRetry(rig, clock, due.Add(time.Minute))
	wantChildArchitectResume(rig, before, calls)
	retried := machine.Claim()
	if retried.State != supervise.StateLaunching || retried.Locator == nil || retried.Budgets != (supervise.Budgets{}) ||
		retried.Session != before.Session || retried.SessionFile != before.SessionFile {
		t.Fatalf("the child's architect after its second retry = %+v, want a process on the same session with fresh budgets", retried)
	}
	rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
	rig.drain()
	if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the child's architect after its second retry registered is %s with budgets %+v, want ready with fresh budgets", ready.State, ready.Budgets)
	}
}

// R62 "Stops end retries": the owning architect parks the child while its architect's retry waits.
func TestTesterCheckAParkOfTheChildEndsItsArchitectsQueuedRetry(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	clock := &childArchitectRetryClock{microClock()}
	rig.sup.deps.Clock = clock
	testerWireRetryHolds(rig)
	machine := admitChildForArchitectRetry(rig)
	before, calls := failChildArchitect(rig, machine, clock.Now())
	due := clock.Now().Add(time.Hour)
	rig.drain()
	wantChildArchitectFailureNotice(rig)
	if starts := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect); len(starts) != 1 || starts[0].request.RetryFailedLaunch == nil {
		t.Fatalf("premise: the failure queued the architect starts %+v, want its one retry", starts)
	}

	testerParkChild(rig)
	drainChildArchitectRetry(rig, clock, due.Add(time.Minute))
	wantNoChildArchitectLaunch(rig, before.Token, calls)
	if starts := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect); len(starts) != 0 {
		t.Errorf("the parked child keeps the architect starts %+v after the retry was due, want the retry finished", starts)
	}
	drainChildArchitectRetry(rig, clock, due.Add(3*time.Hour))
	wantNoChildArchitectLaunch(rig, before.Token, calls)
	if got := machine.Claim(); got.State == supervise.StateLaunching || got.Locator != nil && got.ProcessEndedAt().IsZero() {
		t.Fatalf("the parked child's architect = %+v, want no process", got)
	}
}

// R62 "A stale remedy cannot act" and R39/R57 "starts at most once": the parked child is rerun
// before its failed architect's retry is due.
func TestTesterCheckARerunAfterAParkStartsTheFailedChildArchitectOnce(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	clock := &childArchitectRetryClock{microClock()}
	rig.sup.deps.Clock = clock
	testerWireRetryHolds(rig)
	machine := admitChildForArchitectRetry(rig)
	started := readIssue(t, rig.pool, doorChild)
	before, _ := failChildArchitect(rig, machine, clock.Now())
	due := clock.Now().Add(time.Hour)
	rig.drain()
	wantChildArchitectFailureNotice(rig)
	testerParkChild(rig)

	called := len(rig.rt.Calls())
	rerun := childAt("todo", rig.board.revision(doorChild)+1)
	rig.personMoves("rerun", rerun, doorRootArchitect)
	rig.drain()
	child := readIssue(t, rig.pool, doorChild)
	if child.Phase != phase.Admitted || child.Status != "in_progress" || child.Generation <= started.Generation {
		t.Fatalf("premise: the rerun child = %s in %s at generation %d, want admitted and in_progress past generation %d",
			child.Phase, child.Status, child.Generation, started.Generation)
	}
	atRerun := launchesSince(rig.rt, before.Token, called)
	t.Logf("the rerun launched the child's architect %d times: %+v; its claim is %+v; architect starts %+v",
		len(atRerun), atRerun, machine.Claim(), roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect))
	if len(atRerun) != 1 || atRerun[0].Method != "Resume" || atRerun[0].Spec.ResumeSessionFile != before.SessionFile {
		t.Errorf("the rerun of the child whose architect failed launched %+v, want one resume of %s at once", atRerun, before.SessionFile)
	}
	if len(atRerun) == 1 {
		rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
		rig.drain()
	}

	drainChildArchitectRetry(rig, clock, due.Add(time.Minute))
	drainChildArchitectRetry(rig, clock, due.Add(3*time.Hour))
	total := launchesSince(rig.rt, before.Token, called)
	if len(total) == 0 {
		t.Fatalf("after the rerun and past the old retry's delay nothing started the child's architect: claim %+v, architect starts %+v",
			machine.Claim(), roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect))
	}
	if len(total) != 1 {
		t.Errorf("after the rerun and the old retry's delay the child's architect was launched %d times, want once: %+v", len(total), total)
	}
}
