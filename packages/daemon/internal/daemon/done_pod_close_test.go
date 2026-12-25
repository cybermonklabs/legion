package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestADoneEventDeletesTheLeftChildsPodWithNoIdlePass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLeftPodRig(t, false)
	parkChild(t, rig)
	rig.drain(t)
	leftPodGone(rig)
	resumeLeftPlannerInPod(t, rig, "rebuilt-child-pod")
	if deleted := rig.rt.authorizedTeardowns(); deleted != 1 {
		t.Fatalf("Sandbox teardowns before the done = %d, want the park's one", deleted)
	}
	if _, present := rig.rt.IssueSandbox(rig.issue.Key); !present {
		t.Fatal("the runtime holds no Sandbox of the parked child, want the pod its resumed planner runs in")
	}

	var mu sync.Mutex
	var state string
	var process bool
	var readErr error
	rig.rt.beforeAuthorize = func() {
		mu.Lock()
		defer mu.Unlock()
		readErr = rig.pool.QueryRow(ctx, `select state, locator is not null from claims where token = $1`,
			string(rig.token)).Scan(&state, &process)
	}

	stored := readIssue(t, rig.pool, rig.issue.Key)
	engine := workflow.New(rig.issues, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	queued := rig.queuedBy(t, func() {
		applyFact(t, rig.pool, "dispatch", "person-closes-"+rig.issue.Key, intake.DispatchIssue{Key: rig.issue.Key,
			ResolvedRepo: stored.Repo, Seq: stored.LastDispatchSeq + 1, Type: "issue.closed", Status: record.DoneStatus,
			Title: stored.Title, Parent: *stored.Parent, Rank: stored.Rank, PersonActor: "alice"}, engine)
	})
	rig.drain(t)

	if got := readIssue(t, rig.pool, rig.issue.Key); got.Phase != phase.Done {
		t.Fatalf("the child after the person's done = %s at %s, want it done", got.Phase, got.Status)
	}
	if !slices.Contains(queued, "supervise:issue_close") {
		t.Fatalf("the done queued %v, want the close of the child's claims that only its leave queues", queued)
	}
	if deleted := rig.rt.authorizedTeardowns(); deleted != 2 {
		t.Fatalf("Sandbox teardowns the store authorized = %d, want the park's and the done's with no idle pass; the done queued %v",
			deleted, queued)
	}
	if refused := rig.rt.refusals(); refused != 0 {
		t.Fatalf("Sandbox teardowns the store refused = %d, want none", refused)
	}
	mu.Lock()
	atTeardown, withProcess, err := state, process, readErr
	mu.Unlock()
	if err != nil || atTeardown != string(supervise.StateQueued) || withProcess {
		t.Fatalf("at the done's teardown the planner was %q with a process %t (%v), want it queued with none: the role stops before its pod goes",
			atTeardown, withProcess, err)
	}
	if got := rig.storedClaim(t, rig.token); got.State != supervise.StateQueued || got.Locator != nil || got.Session != "ses-planner" {
		t.Fatalf("the stored planner = %s, locator %+v, session %q; want it queued with its session kept and no process",
			got.State, got.Locator, got.Session)
	}
}
