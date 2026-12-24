package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	teardownTargetPod = "pod-a"
	teardownNewPod    = "pod-b"
)

func TestAnUnownedReleaseWaitsForProjectResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, _ := noRoleRig(t, false)
	rig.rt.ScriptIssuePod(rig.issue.Key, teardownTargetPod)
	pause := openLegionPause(t, rig.pool, time.Now().UTC())
	rig.w.releaseUnownedPods(ctx)
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 || rig.marked(t) {
		t.Fatalf("paused project asked for %v or left a release mark, want neither", asked)
	}
	endLegionPause(t, rig.pool, pause, time.Now().UTC())
	rig.w.releaseUnownedPods(ctx)
	rig.drain(t)
	if got := rig.rt.authorizedTeardowns(); got != 1 {
		t.Fatalf("teardowns after resume = %d, want one", got)
	}
}

func TestAPauseBeforeCommitCancelsAMarkedUnownedRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, _ := noRoleRig(t, false)
	rig.rt.ScriptIssuePod(rig.issue.Key, teardownTargetPod)
	rig.w.releaseUnownedPods(ctx)
	if !rig.marked(t) {
		t.Fatal("the pass did not mark the pod for release")
	}
	var pause int64
	rig.rt.mu.Lock()
	rig.rt.beforeAuthorize = func() { pause = openLegionPause(t, rig.pool, time.Now().UTC()) }
	rig.rt.mu.Unlock()
	rig.drain(t)
	if taken := rig.rt.authorizedTeardowns(); pause == 0 || taken != 0 || rig.marked(t) || rig.rt.refusals() != 1 {
		t.Fatalf("pause = %d, took %d pods, refused %d teardowns, marked = %t; want a pause and one cancellation",
			pause, taken, rig.rt.refusals(), rig.marked(t))
	}
}

func TestARetryOfACommittedReleaseDoesNotTakeADifferentPod(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, _ := noRoleRig(t, false)
	rig.rt.ScriptIssuePod(rig.issue.Key, teardownTargetPod)
	rig.rt.mu.Lock()
	rig.rt.failsAfterAuthorize = 1
	rig.rt.mu.Unlock()
	rig.w.releaseUnownedPods(ctx)
	if err := rig.runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rig.rt.authorizedTeardowns(); got != 1 || !rig.marked(t) || len(rig.records(t).Releases) != 0 {
		t.Fatalf("first attempt took %d pods, marked = %t, releases = %+v; want taken and not yet recorded",
			got, rig.marked(t), rig.records(t).Releases)
	}
	rig.rt.ScriptIssuePod(rig.issue.Key, teardownNewPod)
	teardownDueAgain(t, rig, false)
	rig.drain(t)
	if got := rig.rt.authorizedTeardowns(); got != 1 || rig.marked(t) || len(rig.records(t).Releases) != 1 {
		t.Fatalf("after retry took %d pods, marked = %t, releases = %+v; want only the original release recorded",
			got, rig.marked(t), rig.records(t).Releases)
	}
	if pod, present := rig.rt.IssuePod(rig.issue.Key); !present || pod != teardownNewPod {
		t.Fatalf("the runtime holds %q (present = %t), want %s", pod, present, teardownNewPod)
	}
}

func swapBeforeTeardown(rig *idleRig) {
	rig.rt.mu.Lock()
	defer rig.rt.mu.Unlock()
	rig.rt.beforeAuthorize = func() { rig.rt.ScriptIssuePod(rig.issue.Key, teardownNewPod) }
}

func requireTeardownSparedNewPod(t *testing.T, rig *idleRig) {
	t.Helper()
	if got, refused := rig.rt.authorizedTeardowns(), rig.rt.refusals(); got != 0 || refused == 0 {
		t.Fatalf("teardowns = %d, refusals = %d, want an attempted teardown that took nothing", got, refused)
	}
	if pod, present := rig.rt.IssuePod(rig.issue.Key); !present || pod != teardownNewPod {
		t.Fatalf("the runtime holds %q (present = %t), want the replacement pod %s", pod, present, teardownNewPod)
	}
}

func TestAPodTeardownCannotTakeAPodThatArrivedAfterItWasQueued(t *testing.T) {
	t.Parallel()
	t.Run("unowned release", func(t *testing.T) {
		t.Parallel()
		rig, _ := noRoleRig(t, false)
		rig.rt.ScriptIssuePod(rig.issue.Key, teardownTargetPod)
		swapBeforeTeardown(rig)
		rig.w.releaseUnownedPods(t.Context())
		rig.drain(t)
		requireTeardownSparedNewPod(t, rig)
		if rig.marked(t) {
			t.Fatal("the release mark outlived its cancelled teardown")
		}
	})
	t.Run("left child suspension", func(t *testing.T) {
		t.Parallel()
		rig := leftChildRunningInPod(t, teardownTargetPod)
		swapBeforeTeardown(rig)
		rig.w.closeLeftPods(t.Context())
		rig.drain(t)
		requireTeardownSparedNewPod(t, rig)
		if got := rig.machine.Claim().State; got != supervise.StateQueued {
			t.Fatalf("old pod's planner = %s, want the queued stop to end it", got)
		}
	})
}

func leftChildRunningInPod(t *testing.T, pod string) *idleRig {
	t.Helper()
	rig := newLeftPodRig(t, true)
	rig.rt.ScriptIssuePod(rig.issue.Key, pod)
	loc := fake.SpawnResult{Locator: *podUpdateLocator(rig.token, rig.issue.Key, pod)}
	rig.rt.ScriptSpawn(loc)
	rig.rt.ScriptResume(loc)
	resumeAsOperator(t, rig)
	if loc := rig.machine.Claim().Locator; loc == nil || loc.Sandbox == nil || loc.Sandbox.PodUID != pod {
		t.Fatalf("the planner ran at %+v, want pod %s", loc, pod)
	}
	return rig
}

func TestALeftChildStopCannotEndARoleInADifferentPod(t *testing.T) {
	t.Parallel()
	rig := leftChildRunningInPod(t, teardownNewPod)
	before := len(rig.rt.CallsOf("Stop"))
	at := time.Now().UTC()
	end := record.SuperviseRequest{Op: "end_session", Tree: rig.issue.Tree,
		Generation: rig.issue.Generation, Role: claim.RolePlanner, Reason: "child left the workflow",
		TurnStart: &at, PodUID: teardownTargetPod}
	run := func(end record.SuperviseRequest) {
		t.Helper()
		row := mustOutboxRow(t, rig.issue.Key, end, at)
		row.ID = 100
		if err := rig.runner.execute(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	run(end)
	if stopped := len(rig.rt.CallsOf("Stop")) - before; stopped != 0 || rig.machine.Claim().Locator == nil {
		t.Fatalf("a stop for the old pod made %d stops and left locator %+v", stopped, rig.machine.Claim().Locator)
	}
	end.PodUID = teardownNewPod
	run(end)
	if stopped := len(rig.rt.CallsOf("Stop")) - before; stopped != 1 || rig.machine.Claim().State != supervise.StateQueued {
		t.Fatalf("a stop for the current pod made %d stops and left state %s, want one stop and a queued claim",
			stopped, rig.machine.Claim().State)
	}
}

func TestALeftChildStopDoesNotFollowTheIssueIntoAnotherTree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := leftChildRunningInPod(t, teardownTargetPod)
	at := time.Now().UTC()
	row := mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
		Op: "end_session", Tree: rig.issue.Tree, Generation: rig.issue.Generation,
		Role: claim.RolePlanner, Reason: "child left the workflow", TurnStart: &at, PodUID: teardownTargetPod,
	}, at)
	row.ID = 101
	tag, err := rig.pool.Exec(ctx, "update issues set tree = key, parent = null where key = $1", rig.issue.Key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the child to a tree of its own: %v, %v", tag, err)
	}
	before := len(rig.rt.CallsOf("Stop"))
	if err := rig.runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	if stopped := len(rig.rt.CallsOf("Stop")) - before; stopped != 0 || rig.machine.Claim().Locator == nil {
		t.Fatalf("a stop for the old tree made %d stops and left locator %+v", stopped, rig.machine.Claim().Locator)
	}
}

func TestAReplacementRoundDoesNotTakeADifferentPod(t *testing.T) {
	t.Parallel()
	t.Run("by issue", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, controllers(answeredThenSuspended(claim.RoleTester)),
			controllers(podlessMember(claim.RoleReviewer, supervise.StateQueued, false)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.rt.HoldReplaceIssuePod(func() { rig.rt.ScriptIssuePod(podUpdateIssue, teardownNewPod) })
		testwait.Eventually(t, "the replacement by issue to reach the runtime", func() bool {
			rig.tick()
			return len(rig.byIssueAsks()) > 0
		})
		if made := rig.issueReplacements(); len(made) != 0 {
			t.Fatalf("the runtime replaced %+v, want nothing", made)
		}
		if pod, present := rig.rt.IssuePod(podUpdateIssue); !present || pod != teardownNewPod {
			t.Fatalf("the runtime holds %q (present = %t), want %s", pod, present, teardownNewPod)
		}
	})
	t.Run("through a process", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.HoldReplacePod(func() { rig.rt.FindNoPodToReplace(true) })
		rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)
		testwait.Eventually(t, "the replacement through a process to find its pod gone", func() bool {
			rig.tick()
			return len(rig.rt.CallsOf("ReplacePodNoPod")) > 0
		})
		if made := rig.replacements(); len(made) != 0 {
			t.Fatalf("the runtime replaced %+v, want nothing", made)
		}
	})
}
