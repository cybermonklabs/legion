package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const failedWorkerMovedTo = "LEGION-300"

// TestAFailedTaskWorkerOfAMovedIssueIsNeitherStartedNorStoppedAndARetryStartsItInTheNewTree drives number 9 of
// the move table: a task worker that failed, at each moment a move can come. The worker's two launches fail
// within the hour, so it fails in its issue's tree, LEGION-208. Then the issue moves under LEGION-300. In one
// row the move comes before the launch pass; in one it comes after the pass read the tree and before its stop,
// so the stop runs with the tree read before the move; in one the daemon restarts after the move and loads the
// failed claim from the store. A launch pass then runs over the attempt. It must neither start nor stop the
// failed worker, and the claim stays failed in LEGION-208. An operator's retry then queues the worker again,
// and the next passes start it once, in LEGION-300, with the claim and its row moved there first. No start
// after the move names LEGION-208.
func TestAFailedTaskWorkerOfAMovedIssueIsNeitherStartedNorStoppedAndARetryStartsItInTheNewTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		staleRead bool
		restart   bool
	}{
		{name: "the move comes before the launch pass"},
		{name: "the move comes between the pass's read of the tree and its stop", staleRead: true},
		{name: "the daemon restarts after the move", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReadmitTaskRig(t)
			r.failedWithinTheHour()
			oldTree := r.root
			token := r.worker().Claim().Token
			putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: failedWorkerMovedTo, Repo: secondDeathRepo, DefaultBranch: "main",
				GitHubRepo: secondDeathRepo, Project: "LEGION", Tree: failedWorkerMovedTo, Title: "New root", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "T", HandedOver: true})
			if _, err := r.st.OpenTreeLifecycle(r.ctx, r.w.projectID, failedWorkerMovedTo, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("admit the tree of %s: %v", failedWorkerMovedTo, err)
			}
			if _, err := r.w.pool.Exec(r.ctx, `update issues set tree = $2, parent = $2 where key = $1`, r.root, failedWorkerMovedTo); err != nil {
				t.Fatalf("move %s under %s: %v", r.root, failedWorkerMovedTo, err)
			}

			if tc.staleRead {
				stopped, err := r.w.stopTaskIssueElsewhere(r.ctx, r.snapshot, r.root, oldTree, r.w.outbox.readRuns(r.root))
				if err != nil || stopped {
					t.Fatalf("the stop with tree %s read before the move answered %t, %v; want nothing to stop and the pass going on", oldTree, stopped, err)
				}
			}
			if tc.restart {
				r.restartDaemon(t)
			}
			earlier := movedTaskMark(r.rt)
			passErr := r.launchPass()
			if starts := movedTaskStarts(r.rt, earlier); len(starts) != 0 || failedWorkerEnds(r.rt, token) != 0 {
				t.Fatalf("the launch pass over the failed worker after the move answered %v, started it in trees %v and stopped or released it %d times; want no start and no stop",
					passErr, movedTaskTrees(starts), failedWorkerEnds(r.rt, token))
			}
			if c := r.worker().Claim(); c.State != supervise.StateFailed || c.Tree != oldTree || r.storedClaimTree(t, token) != oldTree {
				t.Fatalf("the failed worker after the launch pass is %s in tree %s, stored in tree %s; want it failed, it and its row in tree %s until a retry",
					c.State, c.Tree, r.storedClaimTree(t, token), oldTree)
			}

			m := r.worker()
			c := m.Claim()
			retry := supervise.TaskRetry{Generation: c.Generation, StoppedRow: c.StoppedStartRow, Stopped: c.StopHolds(), By: supervise.AskedByOperator}
			if p := c.Pending; p != nil && p.TaskLaunch != nil {
				launch := *p.TaskLaunch
				retry.Launch, retry.Binding = &launch, p.ID
			}
			if err := m.PrepareTaskRetry(r.ctx, retry); err != nil {
				t.Fatalf("the operator's retry of the failed worker: %v", err)
			}
			var starts []fake.Call
			var answers []error
			for range 3 {
				answers = append(answers, r.launchPass())
				if starts = movedTaskStarts(r.rt, earlier); len(starts) > 0 {
					break
				}
			}
			stored := r.storedClaimTree(t, token)
			if c := r.worker().Claim(); len(starts) != 1 || starts[0].Spec.Claim != token || starts[0].Spec.Tree != failedWorkerMovedTo ||
				c.Tree != failedWorkerMovedTo || stored != failedWorkerMovedTo || failedWorkerEnds(r.rt, token) != 0 {
				t.Fatalf("after the retry the passes answered %v and started %d workers in trees %v; the claim is %s in tree %s, stored in tree %s, stopped or released %d times; want one start of %s in tree %s, the claim and its row there, and no stop",
					answers, len(starts), movedTaskTrees(starts), c.State, c.Tree, stored, failedWorkerEnds(r.rt, token), token, failedWorkerMovedTo)
			}
		})
	}
}

// launchPass is the roster pass over the attempt taken last, once Dispatch holds it ready to launch, and
// answers what the pass answered.
func (r *readmitTaskRig) launchPass() error {
	r.t.Helper()
	r.revision++
	err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID, LaunchReady: true, ReadinessRevision: r.revision})
	testwait.Returns(r.t, "the worker's decisions in flight to end", r.worker().Wait)
	return err
}

// restartDaemon is the daemon's restart: a new supervisor over the same store, which loads each claim from its
// stored row when a launch reaches it.
func (r *readmitTaskRig) restartDaemon(t *testing.T) {
	t.Helper()
	issues := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	issues.rt.Now = clock.Now
	issues.sup.store, issues.sup.deps.Store = r.st, r.st
	issues.sup.deps.Clock, issues.sup.deps.TaskClaim, issues.sup.deps.TaskProcessHeld = clock, r.st.HasTaskClaim, r.st.TaskProcessHeld
	issues.sup.deps.Specs = specs{project: issues.project, stateDir: t.TempDir(), prompts: composer}
	r.sup, r.rt = issues.sup, issues.rt
	r.w.outbox = &outbox{supervisor: issues.sup}
}

func (r *readmitTaskRig) storedClaimTree(t *testing.T, token claim.Token) string {
	t.Helper()
	var tree string
	if err := r.w.pool.QueryRow(r.ctx, `select tree from claims where token = $1`, string(token)).Scan(&tree); err != nil {
		t.Fatalf("read the stored tree of %s: %v", token, err)
	}
	return tree
}

func failedWorkerEnds(rt *fake.Runtime, token claim.Token) int {
	ends := closingTreeStops(rt, token)
	for _, call := range rt.CallsOf("Release") {
		if call.Released.Claim == token {
			ends++
		}
	}
	return ends
}
