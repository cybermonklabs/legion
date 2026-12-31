package daemon

import (
	"errors"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const childRetrySession = "ses-child-architect"
const childRetryRefusal = "the pod did not start"

type baselineLateEndClock struct{ *heldClock }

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

func TestAHistoricalFailedChildArchitectQueuesARetryWhenATreeClosedByEarlierDispatchReopens(t *testing.T) {
	t.Parallel()
	rig, clock := baselineLateEndRig(t)
	childRecord := rig.member(doorChild, doorRoot, phase.Admitted, "in_progress", "V")
	rig.put(childRecord)
	holdSlot(t, rig.pool, doorChild)
	child := readIssue(t, rig.pool, doorChild)
	failed := supervise.Claim{Token: mustClaimToken(t, doorChild, claim.RoleArchitect), Project: "legion", Tree: doorRoot, TreeEpoch: 1,
		Issue: doorChild, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
		Session: childRetrySession, SessionFile: "/sessions/child-architect.jsonl", FailedAt: clock.Now(),
		Failure: childRetryRefusal, FailureCause: supervise.CauseLaunchRefused, Budgets: supervise.Budgets{LaunchFailures: 2},
		LaunchFailureTimes: []time.Time{clock.Now().Add(-time.Second), clock.Now()}}
	machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
	if err != nil {
		t.Fatalf("store the architect terminal failure from an earlier daemon: %v", err)
	}
	if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != failed.Generation || got.SessionFile != failed.SessionFile {
		t.Fatalf("the historical failed claim = %+v, want the original generation and saved session", got)
	}
	closeRefusedOverTheOpenChild(rig)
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

func TestATerminalFailedChildArchitectQueuesARetryWhenATreeClosedByEarlierDispatchReopens(t *testing.T) {
	t.Parallel()
	rig, clock := baselineLateEndRig(t)
	machine := admitChildForArchitectRetry(rig)
	child := readIssue(t, rig.pool, doorChild)
	closeRefusedOverTheOpenChild(rig)
	machine.OnDurableState(nil)
	before := machine.Claim()
	rig.rt.ScriptResume(fake.SpawnResult{Err: &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1048576, Frame: 1049000}})
	err := machine.Handle(rig.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: *before.Locator, Kind: runtime.Gone, At: clock.Now()},
	})
	var refused *runtime.PromptTooLarge
	if !errors.As(err, &refused) {
		t.Fatalf("the live architect relaunch refusal = %v, want the terminal prompt refusal", err)
	}
	testwait.Returns(t, "the live terminal failure to settle", machine.Wait)
	if got := machine.Claim(); got.State != supervise.StateFailed || got.SessionFile != before.SessionFile {
		t.Fatalf("the live terminal claim = %+v, want it failed on the saved session", got)
	}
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

func (c *baselineLateEndClock) AfterFuncKind(kind supervise.TimerKind, delay time.Duration, f func()) supervise.Cancel {
	return c.AtKind(kind, c.Now().Add(delay), f)
}

func fillSlotsWithOtherTrees(rig *childArchitectRig) []string {
	rig.t.Helper()
	others, ranks := []string{"LEGION-20", "LEGION-21", "LEGION-22"}, []string{"W", "X", "Y"}
	for i, key := range others {
		rig.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
			Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: ranks[i], HandedOver: true, LastDispatchSeq: 1})
		openTree(rig.t, rig.pool, "LEGION", key)
	}
	holdSlot(rig.t, rig.pool, others...)
	return others
}

func registerReopenedRootGate(rig *childArchitectRig) {
	rig.t.Helper()
	root := readIssue(rig.t, rig.pool, doorRoot)
	approval := dispatch.Approval{
		IssueKey: doorRoot, State: "approved", LatestVersion: 1, Version: new(1),
		At: time.Now().UTC(), Seq: 1, By: dispatch.Actor{Kind: "user", ID: "a-person"},
	}
	rig.dispatch.approval = approval
	seq := rig.board.revision(doorRoot)
	read := intake.ReadApproval(approval, seq, time.Now().UTC(), false)
	rig.apply("register-reopened-root-gate", intake.GateRegistered{
		Issue: doorRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-1",
		Generation: root.Generation, By: mustClaimToken(rig.t, doorRoot, claim.RoleArchitect),
		Version: 1, DispatchVersion: approval.LatestVersion, Since: record.EventMark{Seq: seq},
		ApprovedVersion: read.Version, ApprovedMark: read.Mark, ReviewedBy: read.Actor,
	})
}

func childArchitectStartsIn(rig *childArchitectRig, generation uint64) []record.SuperviseRequest {
	rig.t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range roleStartRows(rig.t, rig.pool, doorChild, claim.RoleArchitect) {
		if start.request.Generation == generation {
			starts = append(starts, start.request)
		}
	}
	return starts
}

func closeRootOverItsOpenChildAsAnEarlierDispatchDid(rig *childArchitectRig) {
	rig.t.Helper()
	closed := rootMoved(rig, doorRoot, "root", "U", record.DoneStatus)
	closed.Type = "issue.closed"
	rig.deliver(closed, rig.board.commit(closed))
	rig.settle()
	if root := readIssue(rig.t, rig.pool, doorRoot); root == nil || !root.Lingers() || root.Status != record.DoneStatus || root.StoppedBy != "" {
		rig.t.Fatalf("the root an earlier Dispatch closed over its open child = %+v, want it lingering at done without a stop", root)
	}
}
