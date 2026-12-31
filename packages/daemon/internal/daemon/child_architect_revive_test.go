package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func holdsNotice(notices []record.Notice, kind record.NoticeKind, role claim.Role) bool {
	return slices.ContainsFunc(notices, func(notice record.Notice) bool { return notice.Kind == kind && notice.Role == role })
}

// A child's architect whose relaunches the runtime refuses spends the hour's launch budget. It stays
// launching with its launch held and its session kept, and nothing launches it during the hold, not
// even a later notice of its child. When the failure hour ends it is resumed once on its own session.
// A second fault inside the next hour launches it no more often than the hour's budget before it is
// held again.
func TestAChildsArchitectWhoseLaunchesSpendTheHoursBudgetIsResumedOnItsSessionWhenTheFailureHourEnds(t *testing.T) {
	t.Parallel()
	t.Run("the failure hour ends", func(t *testing.T) {
		t.Parallel()
		rig, machine, booted, held := holdTheChildsArchitect(t)
		called := len(rig.rt.Calls())
		endTheLaunchHold(rig, machine, held)
		launches := launchesSince(rig.rt, booted.Token, called)
		if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != booted.SessionFile {
			t.Fatalf("the end of the failure hour launched the child's architect %+v, want one resume of its session file %s", launches, booted.SessionFile)
		}
		resumed := machine.Claim()
		if resumed.State != supervise.StateLaunching || resumed.Session != booted.Session || resumed.SessionFile != booted.SessionFile ||
			machine.View().WakeWaiting != nil {
			t.Fatalf("the child's architect after the end of its failure hour = %+v waiting on %+v, want it launching on its session %s with no hold",
				resumed, machine.View().WakeWaiting, booted.Session)
		}
		rig.boot(doorChild, claim.RoleArchitect, booted.Session)
		rig.drain()
		if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Session != booted.Session {
			t.Fatalf("the child's architect after its resume's boot = %s on session %q, want ready on its session %s", ready.State, ready.Session, booted.Session)
		}
	})

	t.Run("a second fault inside the next hour", func(t *testing.T) {
		t.Parallel()
		rig, machine, booted, held := holdTheChildsArchitect(t)
		limit := rig.sup.deps.Limits.LaunchFailures
		for range limit + 2 {
			rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start again")})
		}
		called := len(rig.rt.Calls())
		endTheLaunchHold(rig, machine, held)
		launches := launchesSince(rig.rt, booted.Token, called)
		if len(launches) != limit || slices.ContainsFunc(launches, func(call fake.Call) bool {
			return call.Method != "Resume" || call.Spec.ResumeSessionFile != booted.SessionFile
		}) {
			t.Fatalf("the refused relaunches after the end of the failure hour = %+v, want %d resumes of the session file %s, the hour's launch budget",
				launches, limit, booted.SessionFile)
		}
		again := machine.View().WakeWaiting
		if again == nil || again.Kind != supervise.WakeLaunchHeld || !again.At.After(held.At) {
			t.Fatalf("the child's architect after a second fault waits on %+v, want its launch held again past %s", again, held.At)
		}
		if refused := machine.Claim(); refused.State != supervise.StateLaunching || refused.Session != booted.Session || refused.Failure != "" {
			t.Fatalf("the child's architect after a second fault = %+v, want it launching on its session %s without a failure", refused, booted.Session)
		}
		rig.sup.deps.Clock.(*hourClock).pass(50 * time.Minute)
		rig.drain()
		testwait.Returns(t, "the decisions of the child's architect in flight to end", machine.Wait)
		if more := launchesSince(rig.rt, booted.Token, called); len(more) != limit {
			t.Fatalf("the child's architect was launched %d times inside the hour after its second fault, want no more than the hour's budget of %d", len(more), limit)
		}
	})

	t.Run("control: the hold's timer never fires", func(t *testing.T) {
		t.Parallel()
		rig, machine, booted, _ := holdTheChildsArchitect(t)
		called := len(rig.rt.Calls())
		rig.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
		rig.drain()
		testwait.Returns(t, "the decisions of the child's architect in flight to end", machine.Wait)
		if launches := launchesSince(rig.rt, booted.Token, called); len(launches) != 0 {
			t.Fatalf("the child's architect was launched %+v without the end of its hold, want only the hold's end to launch it", launches)
		}
		if waiting := machine.View().WakeWaiting; waiting == nil || waiting.Kind != supervise.WakeLaunchHeld {
			t.Fatalf("the child's architect waits on %+v without the end of its hold, want its launch still held", waiting)
		}
	})
}

// holdTheChildsArchitect boots the child's architect, has the runtime refuse its relaunch after its
// process is gone, and returns it with its launch held for the hour of its failed launches. A later
// notice of the child and most of the hour pass without a launch.
func holdTheChildsArchitect(t *testing.T) (*childArchitectRig, *supervise.Machine, supervise.Claim, supervise.WakeWaiting) {
	t.Helper()
	rig := newTaskNativeChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	booted := machine.Claim()
	if booted.State != supervise.StateReady || booted.Session != "ses-child-architect" || booted.Locator == nil {
		t.Fatalf("the child's architect after its boot = %+v, want it ready on the session it registered", booted)
	}
	called := len(rig.rt.Calls())
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	if err := machine.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *booted.Locator, Kind: runtime.Gone, At: time.Now()}}); err == nil {
		t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
	rig.drain()
	held, waiting := machine.Claim(), machine.View().WakeWaiting
	if limit := rig.sup.deps.Limits.LaunchFailures; held.State != supervise.StateLaunching || held.Budgets.LaunchFailures < limit ||
		held.Failure != "" || held.Session != booted.Session || held.SessionFile != booted.SessionFile || len(held.LaunchFailureTimes) == 0 {
		t.Fatalf("the child's architect after its refused relaunch = %+v, want it launching with the hour's %d launch failures spent and its session kept", held, limit)
	}
	if waiting == nil || waiting.Kind != supervise.WakeLaunchHeld || !waiting.At.Equal(held.LaunchFailureTimes[0].Add(time.Hour)) {
		t.Fatalf("the child's architect after its refused relaunch waits on %+v, want its launch held until an hour after its first failed launch at %v",
			waiting, held.LaunchFailureTimes)
	}
	rig.apply("planner-session-lost", intake.SessionLost{Issue: doorChild, Role: claim.RolePlanner, Detail: "the session file is gone"})
	rig.drain()
	rig.sup.deps.Clock.(*hourClock).pass(50 * time.Minute)
	rig.drain()
	testwait.Returns(t, "the decisions of the child's architect in flight to end", machine.Wait)
	if launches := launchesSince(rig.rt, booted.Token, called); len(launches) != 1 || launches[0].Method != "Resume" {
		t.Fatalf("the child's architect was launched %+v during its hold, want only the one refused resume", launches)
	}
	return rig, machine, booted, *waiting
}

// endTheLaunchHold moves the rig's clock to the end of the hold and fires the hold's timer.
func endTheLaunchHold(rig *childArchitectRig, machine *supervise.Machine, held supervise.WakeWaiting) {
	rig.t.Helper()
	rig.sup.deps.Clock.(*hourClock).passTheHold(held.At)
	testwait.Returns(rig.t, "the decisions of the child's architect in flight to end", machine.Wait)
	rig.drain()
	testwait.Returns(rig.t, "the decisions of the child's architect in flight to end", machine.Wait)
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

var childRetryRefusal = &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1 << 22, Frame: 1 << 23}

func TestAFailedSubArchitectIsRetriedWithFreshBudgetsAfterItsRetryDelay(t *testing.T) {
	t.Parallel()
	rig, clock := newChildArchitectRetryRig(t)
	machine := admitChildForArchitectRetry(rig)
	clock.advance(30 * time.Second)
	before, calls := failChildArchitect(rig, machine, clock.Now())
	due := machine.Claim().FailedAt.Add(rig.sup.deps.Timeouts.LaunchBackoff)

	rig.drain()
	wantChildArchitectFailureNotice(rig)

	rig.apply("planner-session-lost", intake.SessionLost{Issue: doorChild, Role: claim.RolePlanner, Detail: "the session file is gone"})
	rig.drain()
	if root := rig.noticesTo(doorRoot); !holdsNotice(root, "session-lost", claim.RolePlanner) {
		t.Fatalf("the root's architect was published %+v, want the child's later notice while its architect is down", root)
	}
	if child := rig.noticesTo(doorChild); holdsNotice(child, "session-lost", claim.RolePlanner) {
		t.Fatalf("the child's own failed architect was published %+v, want the child's later notice to go above it", child)
	}
	if starts := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect); len(starts) != 1 || starts[0].request.RetryFailedLaunch == nil {
		t.Fatalf("the child's architect starts after its later notice = %+v, want only the failure's retry: no notice of the child starts its architect", starts)
	}
	if again := machine.Claim(); again.State != supervise.StateFailed {
		t.Fatalf("the child's architect after the child's later notice = %s, want still failed", again.State)
	}
	wantNoChildArchitectLaunch(rig, before.Token, calls)

	drainChildArchitectRetry(rig, clock, due.Add(-time.Microsecond))
	wantNoChildArchitectLaunch(rig, before.Token, calls)

	drainChildArchitectRetry(rig, clock, due)
	wantChildArchitectResume(rig, before, calls)
	if again := rig.machine(doorChild, claim.RoleArchitect); again != machine {
		t.Fatal("the daemon made a new architect claim, want the claim that failed")
	}
	retried := machine.Claim()
	if retried.State != supervise.StateLaunching || retried.Locator == nil ||
		retried.Budgets != (supervise.Budgets{}) || retried.Failure != "" ||
		retried.Session != before.Session || retried.SessionFile != before.SessionFile {
		t.Fatalf("the child's architect after retry = %+v, want a process on the same session with fresh budgets and no failure", retried)
	}
	rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
	rig.drain()
	if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the child's architect after registration is %s with budgets %+v, want ready with fresh budgets", ready.State, ready.Budgets)
	}
	wantChildArchitectFailureNotice(rig)
}

func TestAFailedChildArchitectsRetryLeavesTheChildsWorkingPlannerInItsTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		idle bool
	}{{name: "a planner in its turn"}, {name: "a planner between turns", idle: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, clock := newChildArchitectRetryRig(t)
			machine := admitChildForArchitectRetry(rig)
			planner := startChildTaskPlanner(rig, clock.Now(), tc.idle)
			// The workflow writes its retry row on the wall clock. Put the refusal ahead of that
			// clock so the supervisor's one-millisecond delay determines when the row can run.
			clock.advance(30 * time.Second)
			before, calls := failChildArchitect(rig, machine, clock.Now())
			due := machine.Claim().FailedAt.Add(rig.sup.deps.Timeouts.LaunchBackoff)

			rig.drain()
			wantChildArchitectFailureNotice(rig)
			planner.wantStillRunning("the architect's failure")

			drainChildArchitectRetry(rig, clock, due.Add(-time.Microsecond))
			wantNoChildArchitectLaunch(rig, before.Token, calls)
			planner.wantStillRunning("the wait for the architect's retry")

			drainChildArchitectRetry(rig, clock, due)
			planner.wantStillRunning("the architect's retry")
			wantChildArchitectResume(rig, before, calls)
			rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
			rig.drain()
			if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Session != before.Session {
				t.Fatalf("the child's architect after its retry registered is %s on session %q, want ready on %q", ready.State, ready.Session, before.Session)
			}
			planner.wantStillRunning("the retried architect's registration")
		})
	}
}

type childTaskPlanner struct {
	rig     *childArchitectRig
	token   claim.Token
	locator runtime.Locator
	turn    time.Time
	idle    bool
	machine *supervise.Machine
	launch  store.SavedTaskLaunch
	calls   int
}

func startChildTaskPlanner(rig *childArchitectRig, at time.Time, idle bool) childTaskPlanner {
	rig.t.Helper()
	const task = "plan"
	definition := dispatch.WorkflowTask{ID: task, Role: string(claim.RolePlanner)}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: task, TaskKey: task, Definition: definition}
	snapshot := dispatch.WorkflowSnapshot{Issue: doorChild}
	token, err := claim.AgentToken("legion", doorChild, claim.Agent(taskSlotName(taskAgentKey(snapshot, attempt))))
	if err != nil {
		rig.t.Fatalf("derive the planner's task claim: %v", err)
	}
	team, err := rig.st.EnsureAdmittedTaskTeamRun(rig.ctx, "LEGION", doorChild)
	if err != nil || team == "" {
		rig.t.Fatalf("read the child's admitted task team: %q, %v", team, err)
	}
	launch, err := rig.st.ReserveTaskLaunch(rig.ctx, claim.TaskLaunch{
		Issue: doorChild, Task: task, Attempt: attempt.ID, Launch: 1,
	}, team, token)
	if err != nil {
		rig.t.Fatalf("reserve the child's planner task: %v", err)
	}
	locator, err := rig.rt.Spawn(rig.ctx, runtime.SpawnSpec{
		Claim: token, Tree: doorChild, Issue: doorChild, Role: claim.RolePlanner, Generation: 1, TaskScope: true,
	})
	if err != nil {
		rig.t.Fatalf("launch the child task's planner: %v", err)
	}
	turn := at.Truncate(time.Microsecond)
	planner := supervise.Claim{Token: token, Project: "legion", Tree: doorChild, Issue: doorChild, Role: claim.RolePlanner,
		State: supervise.StateWorking, Generation: 1, Session: "ses-child-planner", Locator: &locator, LastTurnStart: turn}
	if idle {
		planner.State, planner.LastTurnStart, planner.LastTurnEnd = supervise.StateIdle, turn.Add(-time.Minute), turn
	}
	delivery := supervise.Delivery{
		ID: launch.BindingID, Task: "Plan the child issue.", PlanTask: task, Role: claim.RolePlanner,
		TaskLaunch: &launch.TaskLaunch, TaskLaunchProof: launch.TaskLaunchProof,
		QueuedAt: planner.LastTurnStart, DeliveredAt: planner.LastTurnStart, ConfirmedAt: planner.LastTurnStart, Ran: true,
	}
	if _, err := rig.st.PutClaimAndDelivery(rig.ctx, planner, delivery); err != nil {
		rig.t.Fatalf("record the planner's claim and task delivery: %v", err)
	}
	if err := rig.st.BindTaskProcess(rig.ctx, launch, planner.Generation); err != nil {
		rig.t.Fatalf("bind the planner's process to its task launch: %v", err)
	}
	if err := rig.st.RecordTaskSession(rig.ctx, launch, planner.Session); err != nil {
		rig.t.Fatalf("record the planner's session on its task launch: %v", err)
	}
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = rig.st.HasTaskClaim, rig.st.TaskProcessHeld
	machine, unpin, found, err := rig.sup.MachineOf(rig.ctx, token)
	if err != nil || !found {
		rig.t.Fatalf("load the child task's planner: found %t, %v", found, err)
	}
	rig.t.Cleanup(unpin)
	return childTaskPlanner{rig: rig, token: token, locator: locator, turn: turn, idle: idle, machine: machine,
		launch: launch, calls: len(rig.rt.Calls())}
}

func (p childTaskPlanner) wantStillRunning(after string) {
	p.rig.t.Helper()
	testwait.Returns(p.rig.t, "the planner's decisions after "+after, p.machine.Wait)
	got := p.machine.Claim()
	turn, open := got.OpenTurn()
	if p.idle {
		if got.State == supervise.StateQueued || got.State == supervise.StateFailed || got.State == supervise.StateLaunching ||
			got.StopHolds() || !got.ProcessEndedAt().IsZero() {
			p.rig.t.Fatalf("the planner after %s = %+v, want it still running between turns, not ended or marked to stop", after, got)
		}
	} else if got.State != supervise.StateWorking || !open || !turn.Equal(p.turn) {
		p.rig.t.Fatalf("the planner after %s = %+v, want it still in the turn it began at %s", after, got, p.turn)
	}
	if got.Locator == nil || got.Locator.Incarnation != p.locator.Incarnation || got.Generation != 1 ||
		got.Session != "ses-child-planner" || got.Tree != doorChild {
		p.rig.t.Fatalf("the planner after %s = %+v, want the same process and session in the child's own tree", after, got)
	}
	launch, err := p.rig.st.ReadTaskLaunch(p.rig.ctx, p.launch.TaskLaunch, p.launch.TeamRun)
	if err != nil || launch.BindingID != p.launch.BindingID || launch.EndedAt != nil ||
		launch.ProcessGeneration != got.Generation || launch.ProcessLocator == nil ||
		launch.ProcessLocator.Incarnation != p.locator.Incarnation || launch.Session != got.Session {
		p.rig.t.Fatalf("the planner's task launch after %s = %+v, %v, want its original live process and binding", after, launch, err)
	}
	for _, call := range p.rig.rt.Calls()[p.calls:] {
		if call.Method == "Stop" && call.Locator.Claim == p.token || call.Method == "Release" && call.Released.Claim == p.token ||
			(call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == p.token {
			p.rig.t.Fatalf("%s reached the planner's process with %s: %+v", after, call.Method, call)
		}
	}
}

// Dispatch refuses a person's close of the root over the open child (R41), so the tree stops through
// the root's backlog instead (R36). Once that stop holds the child, nothing starts its failed
// architect, also after the root's own todo; the child's own todo starts it again on its session.
func TestAStopThroughTheParentHoldsAFailedChildArchitectUntilTheChildsOwnTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// failsAsTheStopLands fails the architect after Dispatch commits the root's stop and before
		// the daemon applies it, so the failure meets a tree that still runs.
		failsAsTheStopLands bool
	}{
		{name: "a failure before the stop"},
		{name: "a failure as the stop lands", failsAsTheStopLands: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, clock := newChildArchitectRetryRig(t)
			machine := admitChildForArchitectRetry(rig)
			generation := readIssue(t, rig.pool, doorChild).Generation
			var before supervise.Claim
			var calls int
			if !tc.failsAsTheStopLands {
				before, calls = failChildArchitect(rig, machine, clock.Now())
			}
			closeRefusedOverTheOpenChild(rig)
			stop := rootMoved(rig, doorRoot, "root", "U", "backlog")
			committed := rig.commitMove(stop)
			if tc.failsAsTheStopLands {
				before, calls = failChildArchitect(rig, machine, clock.Now())
			}
			failed := machine.Claim()
			starts := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect)
			if len(starts) != 1 || starts[0].request.RetryFailedLaunch == nil || *starts[0].request.RetryFailedLaunch != failed.Generation {
				t.Fatalf("the architect's failure queued %+v, want one retry for launch %d before the stop is applied", starts, failed.Generation)
			}
			due := clock.Now().Add(time.Hour)
			rig.deliver(stop, committed)
			rig.settle()
			if root := readIssue(t, rig.pool, doorRoot); root == nil || !root.Lingers() || root.Status != "backlog" {
				t.Fatalf("the root after a person's backlog = %+v, want its tree lingering in the backlog", root)
			}
			wantChildHeldByTheRootsStop(rig)
			drainChildArchitectRetry(rig, clock, due.Add(time.Minute))
			wantNoChildArchitectLaunch(rig, before.Token, calls)
			if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != failed.Generation || got.Session != before.Session {
				t.Fatalf("the child's architect while the root's stop holds it = %+v, want its failed launch %d on its session", got, failed.Generation)
			}

			reopenTheRoot(rig, before.Token)
			if got := readIssue(t, rig.pool, doorChild).Generation; got != generation {
				t.Fatalf("reopening the root changed the child's generation to %d, want it kept at %d", got, generation)
			}
			drainChildArchitectRetry(rig, clock, due.Add(2*time.Minute))
			wantNoChildArchitectLaunch(rig, before.Token, calls)

			resumeTheChild(rig)
			registerTheRootsGateAgain(rig)
			wantAdmittedChild(rig)
			wantSlot(rig, doorChild, true)
			drainChildArchitectRetry(rig, clock, due.Add(3*time.Minute))
			wantChildArchitectResume(rig, before, calls)
		})
	}
}

func TestAFailedChildArchitectQueuesARetryWhenATreeClosedByEarlierDispatchReopens(t *testing.T) {
	t.Parallel()
	t.Run("the suspension settles before reopening", func(t *testing.T) {
		testHistoricalChildArchitectRetry(t, true)
	})
	t.Run("the suspension settles after reopening", func(t *testing.T) {
		testHistoricalChildArchitectRetry(t, false)
	})
}

func testHistoricalChildArchitectRetry(t *testing.T, settleBeforeReopen bool) {
	t.Helper()
	rig, clock := newChildArchitectRetryRig(t)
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
	if settleBeforeReopen {
		if drained, _ := rig.runner.drain(rig.ctx, doorChild, record.LaneKinds(record.LaneLifecycle)); !drained {
			t.Fatal("the child's lifecycle outbox did not settle the linger's end")
		}
		if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != failed.Generation {
			t.Fatalf("the child after settling the linger's end = %+v, want its architect still failed at launch %d", got, failed.Generation)
		}
	}

	others := fillSlotsWithOtherTrees(rig)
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
	if got := readIssue(t, rig.pool, doorChild); got.Generation != child.Generation || got.StoppedBy != "" {
		t.Fatalf("the child after reopening its tree = %+v, want the original generation %d without a stop", got, child.Generation)
	}
	retries := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect)
	if len(retries) != 1 {
		t.Fatalf("the reopened tree queued %d architect starts, want one retry of launch %d", len(retries), failed.Generation)
	}
	retry := retries[0]
	if start := retry.request; start.Generation != child.Generation || start.RetryFailedLaunch == nil || *start.RetryFailedLaunch != failed.Generation {
		t.Fatalf("the reopened tree queued %+v, want a retry of launch %d at issue generation %d", start, failed.Generation, child.Generation)
	}
	if settleBeforeReopen {
		return
	}

	closeRigRoot(rig, others[0], others[0], "W")
	closeRigRoot(rig, others[1], others[1], "X")
	wantSlot(rig, doorChild, true)

	var endPending bool
	if err := rig.pool.QueryRow(rig.ctx, `select exists (
		select 1 from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'end_session' and payload->>'role' = 'architect')`, doorChild).Scan(&endPending); err != nil || !endPending {
		t.Fatalf("the reopened tree has an architect suspension still queued = %t (%v), want it outstanding", endPending, err)
	}
	called := len(rig.rt.Calls())
	clock.advance(2 * time.Hour)
	rig.runner.now = clock.Now
	if err := rig.runner.runRow(rig.ctx, retry.row); err != nil {
		t.Fatalf("deliver the due retry ahead of the suspension: %v", err)
	}
	if launches := launchesSince(rig.rt, failed.Token, called); len(launches) != 0 {
		t.Fatalf("the retry launched %+v while the suspension was still queued, want no launch", launches)
	}
	var attempts int
	if err := rig.pool.QueryRow(rig.ctx, `select attempts from outbox where id = $1`, retry.row.ID).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("the queued retry after delivery has %d attempts (%v), want one attempt held by the pending suspension", attempts, err)
	}
	if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != failed.Generation || got.LastStartRow != failed.LastStartRow {
		t.Fatalf("the architect while its suspension is queued = %s at launch %d, start row %d, want failed at launch %d with start row %d",
			got.State, got.Generation, got.LastStartRow, failed.Generation, failed.LastStartRow)
	}
	drainChildArchitectRetry(rig, clock, clock.Now().Add(time.Minute))
	wantChildArchitectResume(rig, failed, called)
}

func TestAFailedSubArchitectRestartsOnceWhenItsOwnChildCloses(t *testing.T) {
	t.Parallel()
	rig, clock := newChildArchitectRetryRig(t)
	machine := admitChildForArchitectRetry(rig)
	rig.personMoves("release-grandchild", dispatch.Issue{
		Key: doorGrandchild, Status: "todo", Title: doorGrandchild, Parent: new(doorChild), Rank: "W",
		ResolvedRepo: "acme/widgets", LastSeq: 2, HandedOver: true, Labels: []string{dispatch.LegionLabel},
	}, dispatch.Actor{Kind: "session", ID: childRetrySession})
	rig.drain()
	grandchild := readIssue(t, rig.pool, doorGrandchild)
	if grandchild == nil || grandchild.Status != "in_progress" || grandchild.Phase != phase.Admitted ||
		grandchild.Parent == nil || *grandchild.Parent != doorChild {
		t.Fatalf("the grandchild after admission = %+v, want it in progress under %s", grandchild, doorChild)
	}
	wantChildStillInNativeAdmission(rig)
	clock.advance(30 * time.Second)
	before, calls := failChildArchitect(rig, machine, clock.Now())
	due := machine.Claim().FailedAt.Add(rig.sup.deps.Timeouts.LaunchBackoff)

	hints := commitGrandchildClose(rig)
	deliverClose := func() {
		for _, hint := range hints {
			if err := rig.queue.reconcile(rig.admissionCtx(rig.ctx), hint); err != nil {
				t.Fatalf("reconcile %s of %s at revision %d: %v", hint.Kind, hint.Issue, hint.Revision, err)
			}
		}
		rig.drain()
	}
	deliverClose()
	if closed := readIssue(t, rig.pool, doorGrandchild); closed == nil || closed.Status != record.DoneStatus ||
		closed.Phase != phase.Done || closed.LastDispatchSeq < hints[0].Revision {
		t.Fatalf("the grandchild after its verified close = %+v, want done at revision %d", closed, hints[0].Revision)
	}
	wantChildStillInNativeAdmission(rig)
	drainChildArchitectRetry(rig, clock, due.Add(-time.Microsecond))
	wantNoChildArchitectLaunch(rig, before.Token, calls)

	drainChildArchitectRetry(rig, clock, due)
	wantChildArchitectResume(rig, before, calls)
	rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
	generation := machine.Claim().Generation
	deliverClose()
	drainChildArchitectRetry(rig, clock, due.Add(2*time.Minute))
	wantChildArchitectResume(rig, before, calls)
	wantChildStillInNativeAdmission(rig)
	if got := machine.Claim(); got.State != supervise.StateReady || got.Generation != generation {
		t.Fatalf("after the close was replayed, the child's architect is %s at generation %d, want ready at generation %d",
			got.State, got.Generation, generation)
	}
}

func TestAChildArchitectThatFailsAgainAfterItsRetryWaitsTwiceAsLong(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ready bool
	}{
		{name: "the retry fails before the architect is ready"},
		{name: "the retry fails soon after the architect is ready", ready: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, clock := newChildArchitectRetryRig(t)
			clock.advance(30 * time.Second)
			base := rig.sup.deps.Timeouts.LaunchBackoff
			tooLarge := &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1 << 22, Frame: 1 << 23}
			machine := admitChildForArchitectRetry(rig)
			failAfterReady := func() supervise.Claim {
				t.Helper()
				clock.advance(500 * time.Microsecond)
				before := machine.Claim()
				if before.State != supervise.StateReady || before.Locator == nil {
					t.Fatalf("the architect before its failure = %+v, want it ready", before)
				}
				rig.rt.ScriptResume(fake.SpawnResult{Err: tooLarge})
				_ = machine.Handle(rig.ctx, supervise.RuntimeObservation{
					Observation: runtime.Observation{Locator: *before.Locator, Kind: runtime.Gone, At: clock.Now()},
				})
				testwait.Returns(t, "the architect's failure", machine.Wait)
				failed := machine.Claim()
				if failed.State != supervise.StateFailed {
					t.Fatalf("the architect after its process died and its resume was refused = %+v, want failed", failed)
				}
				rig.drain()
				return failed
			}
			stillFailed := func(failed supervise.Claim, at time.Time) bool {
				t.Helper()
				drainChildArchitectRetry(rig, clock, at)
				got := machine.Claim()
				return got.State == supervise.StateFailed && got.Generation == failed.Generation
			}
			first := failAfterReady()
			if !stillFailed(first, first.FailedAt.Add(base-time.Microsecond)) {
				t.Fatalf("the first retry started before its delay of %s: %+v", base, machine.Claim())
			}
			if !tc.ready {
				rig.rt.ScriptResume(fake.SpawnResult{Err: tooLarge})
			}
			if stillFailed(first, first.FailedAt.Add(base)) {
				t.Fatalf("the first retry did not start at its delay of %s: %+v", base, machine.Claim())
			}
			second := machine.Claim()
			if tc.ready {
				rig.boot(doorChild, claim.RoleArchitect, childRetrySession)
				rig.drain()
				second = failAfterReady()
			} else if second.State != supervise.StateFailed || second.Generation == first.Generation {
				t.Fatalf("the retry whose resume was refused = %+v, want a second failure", second)
			}
			if !stillFailed(second, second.FailedAt.Add(2*base-time.Microsecond)) {
				t.Fatalf("the second failure's retry started before %s, twice the first delay: %+v", 2*base, machine.Claim())
			}
			if stillFailed(second, second.FailedAt.Add(2*base)) {
				t.Fatalf("the second failure's retry did not start at %s, twice the first delay: %+v", 2*base, machine.Claim())
			}
		})
	}
}

type childArchitectRetryClock struct{ *heldClock }

func (c *childArchitectRetryClock) AfterFuncKind(kind supervise.TimerKind, delay time.Duration, f func()) supervise.Cancel {
	return c.AtKind(kind, c.Now().Add(delay), f)
}

func newChildArchitectRetryRig(t *testing.T) (*childArchitectRig, *childArchitectRetryClock) {
	rig := newTaskNativeChildArchitectRig(t)
	clock := &childArchitectRetryClock{microClock()}
	rig.sup.deps.Clock = clock
	rig.sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
		return childArchitectRetryHolds(ctx, rig.sup.store, c, generation)
	}
	return rig, clock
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
	rig.rt.ScriptResume(fake.SpawnResult{Err: childRetryRefusal})
	err := machine.Handle(rig.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: *before.Locator, Kind: runtime.Gone, At: at},
	})
	var refusal *runtime.PromptTooLarge
	if !errors.As(err, &refusal) {
		rig.t.Fatalf("the relaunch refusal = %v, want the terminal prompt refusal", err)
	}
	testwait.Returns(rig.t, "the architect's terminal failure to settle", machine.Wait)
	failed := machine.Claim()
	if failed.State != supervise.StateFailed || failed.Session != before.Session || failed.SessionFile != before.SessionFile {
		rig.t.Fatalf("the child's architect after its terminal start refusal = %+v, want failed with its session kept", failed)
	}
	if got := launchesSince(rig.rt, before.Token, calls); len(got) != 1 || got[0].Method != "Resume" {
		rig.t.Fatalf("the architect's process death reached the runtime with %+v, want the one refused resume", got)
	}
	return before, len(rig.rt.Calls())
}

func drainChildArchitectRetry(rig *childArchitectRig, clock *childArchitectRetryClock, at time.Time) {
	rig.t.Helper()
	clock.advance(at.Sub(clock.Now()))
	wallClock := rig.runner.now
	rig.runner.now = clock.Now
	defer func() { rig.runner.now = wallClock }()
	if drained, _ := rig.runner.drain(rig.ctx, doorChild, record.LaneKinds(record.LaneLifecycle)); !drained {
		rig.t.Fatalf("the child's lifecycle outbox could not drain at %s", at)
	}
	clock.run(func(timer *heldTimer) bool {
		return timer.kind == supervise.TimerRelaunch && !timer.moment.After(at)
	})
	testwait.Returns(rig.t, "the architect's retry decisions to settle", rig.machine(doorChild, claim.RoleArchitect).Wait)
}

func wantNoChildArchitectLaunch(rig *childArchitectRig, token claim.Token, calls int) {
	rig.t.Helper()
	if got := launchesSince(rig.rt, token, calls); len(got) != 0 {
		rig.t.Fatalf("before the failed launches aged out the runtime saw %+v, want no architect launch", got)
	}
}

func wantChildArchitectResume(rig *childArchitectRig, before supervise.Claim, calls int) {
	rig.t.Helper()
	if got := launchesSince(rig.rt, before.Token, calls); len(got) != 1 || got[0].Method != "Resume" ||
		got[0].Spec.ResumeSessionFile != before.SessionFile {
		rig.t.Fatalf("after the retry became due the runtime saw %+v, want one automatic resume of %s", got, before.SessionFile)
	}
}

func wantChildArchitectFailureNotice(rig *childArchitectRig) {
	rig.t.Helper()
	parent := rig.noticesTo(doorRoot)
	var failures []record.Notice
	for _, notice := range parent {
		if notice.Kind == "worker-died" && notice.Role == claim.RoleArchitect {
			failures = append(failures, notice)
		}
	}
	if len(failures) != 1 {
		rig.t.Errorf("the parent's architect received %d architect failure notices, want one for %s: %+v", len(failures), doorChild, parent)
		return
	}
	notice := failures[0]
	reason := strings.ToLower(notice.Reason)
	if !strings.Contains(notice.Reason, doorChild) || notice.Failure == nil ||
		!strings.Contains(notice.Failure.StartFailure, childRetryRefusal.Error()) || strings.Contains(reason, "phase start") ||
		!strings.Contains(reason, "retries the failed claim after its retry delay") {
		rig.t.Errorf("the parent's notice = %+v with failure %+v, want the child's actual failure", notice, notice.Failure)
	}
	if child := rig.noticesTo(doorChild); holdsNotice(child, "worker-died", claim.RoleArchitect) {
		rig.t.Errorf("the child's failed architect received its own failure notice: %+v", child)
	}
}

type childArchitectCloseBoard struct {
	*childArchitectBoard
	close lateFailEvent
}

func (b childArchitectCloseBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.childArchitectBoard.WorkflowSnapshot(ctx, key)
	if err != nil || key != b.close.IssueKey {
		return snapshot, err
	}
	snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
		Value: record.DoneStatus, IssueRevision: snapshot.Revision,
		Changed: &dispatch.WorkflowPeopleSource{
			EventID: b.close.ID, Sequence: b.close.Seq, Actor: b.close.Actor, At: b.close.CreatedAt,
		},
	}}
	return snapshot, nil
}

func commitGrandchildClose(rig *childArchitectRig) []intake.IssueHint {
	rig.t.Helper()
	closed := lateFailVerifiedClose(doorGrandchild, doorChild, time.Now().UTC())
	hints := rig.board.commit(intake.DispatchIssue{
		Key: doorGrandchild, Parent: doorChild, Type: "issue.closed", Status: record.DoneStatus,
		Title: doorGrandchild, ResolvedRepo: "acme/widgets", Rank: "W",
		Seq: rig.board.revision(doorGrandchild) + 1, ActorSession: closed.Actor.ID, StatusChanged: true,
	})
	if len(hints) != 2 || hints[1].Issue != doorChild || hints[1].Kind != "child.status" {
		rig.t.Fatalf("the grandchild's close produced %+v, want the close and the notification of its parent", hints)
	}
	hints[0].Lifecycle = false
	closed.ID, closed.Seq = hints[0].Event, hints[0].Revision
	closed.Payload["rank"], closed.Payload["resolved_repo"] = "W", "acme/widgets"
	raw, err := json.Marshal(closed)
	if err != nil {
		rig.t.Fatalf("encode the verified close of %s: %v", doorGrandchild, err)
	}
	rig.board.mu.Lock()
	events := rig.board.events[doorGrandchild]
	events[len(events)-1] = raw
	rig.board.mu.Unlock()
	rig.queue.client = childArchitectCloseBoard{childArchitectBoard: rig.board, close: closed}
	return hints
}
