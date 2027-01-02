package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

func TestAChildArchitectResumesAtItsOriginalFailureHourAfterRestartAndReparent(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	failureClock := &waveClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	rig.sup.deps.Clock = failureClock
	rig.work.limits = rig.sup.deps.Limits
	rig.st.PublishArchitectFailures(rig.work.limits.LaunchFailures, rig.work.queueArchitectFailure)

	const newParent = doorGrandchild
	rig.put(rig.member(newParent, doorRoot, phase.Admitted, "in_progress", "W"))
	for _, parent := range []struct{ issue, session string }{
		{doorRoot, doorRootArchitect.ID},
		{newParent, "ses-new-parent-architect"},
	} {
		token := mustClaimToken(t, parent.issue, claim.RoleArchitect)
		if _, err := rig.st.PutClaim(rig.ctx, supervise.Claim{
			Token: token, Project: "legion", Tree: doorRoot, Issue: parent.issue, Role: claim.RoleArchitect,
			State: supervise.StateWorking, Generation: 1, Locator: pluginTestLocator(token),
			Session: parent.session, SessionFile: doorSessionFile(parent.session),
		}); err != nil {
			t.Fatalf("record the architect of %s: %v", parent.issue, err)
		}
	}
	machine, booted := bootChildArchitect(rig)
	deathAt := failureClock.Now()
	refusalAt := deathAt.Add(time.Minute)
	originalEnd := deathAt.Add(time.Hour)
	rig.rt.OnResume = func(context.Context) error {
		failureClock.mu.Lock()
		failureClock.now = refusalAt
		failureClock.mu.Unlock()
		return nil
	}
	const refusal = "the pod did not start"
	refuseChildArchitectRelaunch(rig, machine, booted, refusal)
	testwait.Returns(t, "the failed child architect's hold to be recorded", machine.Wait)
	before := machine.Claim()
	wantFailures := []time.Time{deathAt, refusalAt}
	if !slices.EqualFunc(before.LaunchFailureTimes, wantFailures, time.Time.Equal) {
		t.Fatalf("the child architect recorded launch failures at %v, want the death and the later refusal at %v", before.LaunchFailureTimes, wantFailures)
	}
	if hold := machine.WaitingWake(); hold == nil || hold.Kind != supervise.WakeLaunchHeld || !hold.At.Equal(originalEnd) {
		t.Fatalf("the failed architect waits on %+v before restart, want its launch held until %s", hold, originalEnd)
	}
	wantBudget := record.FailureBudget{Count: 2, Limit: 2}
	if notices := slices.DeleteFunc(noticesOfKind(t, rig.pool, doorChild, "worker-died"), func(n record.Notice) bool {
		return !record.LaunchesFailing(n)
	}); len(notices) != 1 || notices[0].Failure.StartFailure != refusal || notices[0].Failure.LaunchFailures != wantBudget {
		t.Fatalf("the failed architect queued %+v before restart, want one notice of its two failed launches", notices)
	}

	rig.sup.stop()
	clock := &waveClock{now: originalEnd.Add(-10 * time.Minute)}
	restartHeldChildSupervisor(rig, clock)
	saved, found, err := rig.st.ReadClaim(rig.ctx, booted.Token)
	if err != nil || !found || saved.State != supervise.StateLaunching || saved.Generation != before.Generation || saved.Locator != nil ||
		saved.Session != booted.Session || saved.SessionFile != booted.SessionFile || saved.LastStartFailure != refusal ||
		saved.Budgets.LaunchFailures != wantBudget.Count ||
		!slices.EqualFunc(saved.LaunchFailureTimes, wantFailures, time.Time.Equal) {
		t.Fatalf("the restarted store read claim %+v (found %t, err %v), want the held generation %d and its original session and failures",
			saved, found, err, before.Generation)
	}
	machine = rig.machine(doorChild, claim.RoleArchitect)
	wantHeldUntilOriginalEnd := func(stage string) {
		t.Helper()
		if launches := launchesOf(rig.rt, booted.Token); len(launches) != 0 {
			t.Fatalf("%s launched the held child architect %+v before the original failure hour ended", stage, launches)
		}
		if hold := machine.WaitingWake(); hold == nil || hold.Kind != supervise.WakeLaunchHeld || !hold.At.Equal(originalEnd) {
			t.Fatalf("%s left the child architect waiting on %+v, want its original failure-hour deadline %s", stage, hold, originalEnd)
		}
	}
	wantHeldUntilOriginalEnd("boot")
	moveHeldChildToParent(rig, newParent)
	rig.drain()
	wantHeldUntilOriginalEnd("the parent move")
	wantNotice := func() {
		t.Helper()
		var recipients []string
		for _, sent := range rig.published.publishes() {
			n, ok := sent.payload.(record.Notice)
			if ok && record.LaunchesFailing(n) {
				recipients = append(recipients, sent.topic)
				if n.Failure.StartFailure != refusal || n.Failure.LaunchFailures != wantBudget {
					t.Errorf("the child architect's failure notice has %+v, want the recorded refusal and budget %+v", n.Failure, wantBudget)
				}
			}
		}
		if want := architectTopic(t, newParent); !slices.Equal(recipients, []string{want}) {
			t.Fatalf("the held child architect's failure went to %v, want one notice to its new immediate parent %s", recipients, want)
		}
	}
	wantNotice()

	clock.advanceTo(originalEnd.Add(-time.Microsecond))
	wantHeldUntilOriginalEnd("advancing to just before the deadline")
	clock.advanceTo(originalEnd)
	testwait.Returns(t, "the recovered child architect's timer decision", machine.Wait)
	launches := launchesOf(rig.rt, booted.Token)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.Generation != before.Generation+1 ||
		launches[0].Spec.ResumeSessionID != booted.Session || launches[0].Spec.ResumeSessionFile != booted.SessionFile {
		t.Fatalf("the restored timer launched the child architect %+v, want one resume of the original session %s from %s", launches, booted.Session, booted.SessionFile)
	}
	rig.boot(doorChild, claim.RoleArchitect, booted.Session)
	rig.drain()
	ready, found, err := rig.st.ReadClaim(rig.ctx, booted.Token)
	if err != nil || !found || ready.State != supervise.StateReady || ready.Locator == nil || ready.Generation != before.Generation+1 ||
		ready.Session != booted.Session || ready.SessionFile != booted.SessionFile || machine.WaitingWake() != nil {
		t.Fatalf("after recovery the stored child architect is %+v (found %t, err %v), want ready on its original session with no hold", ready, found, err)
	}
	if launches := launchesOf(rig.rt, booted.Token); len(launches) != 1 {
		t.Fatalf("once ready the child architect has %+v launches since restart, want the single timer resume", launches)
	}
	wantNotice()
}

func restartHeldChildSupervisor(rig *childArchitectRig, clock *waveClock) {
	rig.t.Helper()
	st, err := testpg.OpenStore(rig.ctx, rig.pool.Config().ConnString())
	if err != nil {
		rig.t.Fatalf("reopen the claims store: %v", err)
	}
	rig.t.Cleanup(st.Close)
	st.PublishArchitectFailures(rig.work.limits.LaunchFailures, rig.work.queueArchitectFailure)
	old := rig.sup
	sup, rt := newOutboxSupervisor(rig.t, old.project, old.stateDir)
	onTheClaimsStore(sup, st, false)
	sup.deps.Clock = clock
	sup.deps.StepStands, sup.deps.RootHears, sup.deps.RootTask = old.deps.StepStands, old.deps.RootHears, old.deps.RootTask
	sup.deps.CheckProcessStart = old.deps.CheckProcessStart
	sup.OnDurableState(old.durableState)
	rig.st, rig.sup, rig.rt = st, sup, rt
	rig.runner.supervisor, rig.runner.trees, rig.work.bootStore = sup, st, st

	claims, err := sup.LiveClaims(rig.ctx)
	if err != nil {
		rig.t.Fatalf("read live claims at restart: %v", err)
	}
	unfinished, err := sup.restore(rig.ctx, claims)
	if err != nil {
		rig.t.Fatalf("restore live claims at restart: %v", err)
	}
	boot := &supervision{log: sup.log, supervisor: sup, runtime: rt, refreshGate: sup.deps.RefreshGate}
	if refused := boot.launchUnfinished(rig.ctx, waitingLaunches(unfinished), recordedDeaths(claims)...); len(refused) != 0 {
		rig.t.Fatalf("boot refused unfinished launches: %v", refused)
	}
}

func moveHeldChildToParent(rig *childArchitectRig, parent string) {
	rig.t.Helper()
	before, err := rig.board.IssueRow(rig.ctx, doorChild)
	if err != nil || intake.ParentKey(before.Parent) != doorRoot {
		rig.t.Fatalf("read the child before re-parenting: %+v, %v; want its original parent %s", before, err, doorRoot)
	}
	hint := intake.IssueHint{Issue: doorChild, Revision: before.LastSeq + 1, Kind: "issue.updated", ParentChanged: true}
	rig.board.mu.Lock()
	rig.board.event++
	hint.Event = rig.board.event
	raw := issueEventWithID(hint.Event, hint.Issue, hint.Revision, hint.Kind, dispatch.Actor{Kind: "user", ID: "a-person"}, map[string]any{
		"key": doorChild, "status": before.Status, "title": before.Title, "rank": before.Rank, "labels": before.Labels,
		"resolved_repo": before.ResolvedRepo, "parent": parent, "ancestors": []string{parent, doorRoot}, "changed": []string{"parent"},
	})
	rig.board.events[doorChild] = append(rig.board.events[doorChild], raw)
	rig.board.mu.Unlock()
	if err := rig.queue.reconcile(rig.admissionCtx(rig.ctx), hint); err != nil {
		rig.t.Fatalf("reconcile the child's parent move: %v", err)
	}
	if moved := readIssue(rig.t, rig.pool, doorChild); moved == nil || moved.Tree != doorRoot || intake.ParentKey(moved.Parent) != parent {
		rig.t.Fatalf("the child after the parent move is %+v, want it under %s in its original tree %s", moved, parent, doorRoot)
	}
}

func bootChildArchitect(rig *childArchitectRig) (*supervise.Machine, supervise.Claim) {
	rig.t.Helper()
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	booted := machine.Claim()
	if booted.State != supervise.StateReady || booted.Session != "ses-child-architect" || booted.Locator == nil {
		rig.t.Fatalf("the child's architect after its boot = %+v, want it ready on the session it registered", booted)
	}
	return machine, booted
}

func refuseChildArchitectRelaunch(rig *childArchitectRig, machine *supervise.Machine, booted supervise.Claim, reason string) {
	rig.t.Helper()
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New(reason)})
	if err := machine.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *booted.Locator, Kind: runtime.Gone, At: rig.sup.deps.Clock.Now(),
	}}); err == nil {
		rig.t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
}

// holdTheChildsArchitect boots the child's architect, has the runtime refuse its relaunch after its
// process is gone, and returns it with its launch held for the hour of its failed launches. A later
// notice of the child and most of the hour pass without a launch.
func holdTheChildsArchitect(t *testing.T) (*childArchitectRig, *supervise.Machine, supervise.Claim, supervise.WakeWaiting) {
	t.Helper()
	rig := newTaskNativeChildArchitectRig(t)
	machine, booted := bootChildArchitect(rig)
	called := len(rig.rt.Calls())
	refuseChildArchitectRelaunch(rig, machine, booted, "the pod did not start")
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
