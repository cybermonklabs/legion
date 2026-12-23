package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A implements; B, the task that merges, needs A and implements nothing, and its one step is the
// planner's, which plan validation takes for a task with no implementer. A person merges A's pull
// request into main before B's join ends, so the outbox opens no pull request for B
// (daemon/outbox_task_branch.go's openTaskPullRequest).
// B's planner reports its plan. A person then opens a pull request of B's branch onto main, #60,
// and merges it, so B's own pull request merged to main (onMainByOwnPullRequest), whose merge's
// gate passes with no head check.
//
//   - The planner names no commit, as its role completes (the route asks a commit of the
//     implementer, the merger and a deployment's roles alone, api/handoff.go): B's last step passes
//     at no commit and no pull request, an empty passed head.
//   - The control: the planner names its branch's head, so B's passed head is not empty.
//
// B must leave its merge's gate and the issue its merging: B's last step's pass is taken, and after
// #60 merged to main the issue stands past merging (verifying, or done), B no longer running. The
// test logs B's passed head at each point, the head a later reader would read.
func TestAMergeTaskThatPassedAtNoHeadAndWhoseOwnPullRequestMergedToMainEndsItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, commit string }{
		{name: "the planner names no commit"},
		{name: "control: the planner names its branch's head", commit: "head-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"planner"}, agents: []claim.Agent{"planner-b"}, needs: []string{"a"}, state: record.TaskWaiting})
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			pullA := f.pulls["a"]
			mustTake(t, "a person's merge of A's pull request into main", apply("merged-a", intake.PullRequestMerged{
				Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
			joinsEndAll(t, f.pool, f.engine)
			deliverStart(t, f.pool, f.issue.Key, "b", claim.RolePlanner)
			planned := completedBy(t, f.issue.Key, claim.RolePlanner, "planner-b", "b", "")
			planned.Commit, planned.HandoffRecord = tc.commit, "b-plan"
			planned.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", claim.RolePlanner).Entry.Entry
			result, err := completionAnswered(t, f, "b-plan", planned)
			b := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			t.Logf("after B's planner's plan: error %v; refusal %+v; issue in %s; B = state %s, place %+v, wait %q, passed head %q, joined head %q",
				err, result.Refusal, issueAt(t, f.pool, f.issue.Key), b.State, b.Place, b.StepWait, b.PassedHead, b.JoinedHead)
			if err != nil || result.Refusal != nil {
				t.Fatalf("B's planner's plan was not taken: error %v, refusal %+v; B stays at its step %+v", err, result.Refusal, b.Place)
			}
			if b.PassedHead != tc.commit {
				t.Fatalf("B's passed head after its planner's report = %q, want %q", b.PassedHead, tc.commit)
			}
			branchB := taskBranch(t, f.pool, f.issue.Key, "b")
			mustTake(t, "a person's pull request #60 of B's branch onto main", apply("opened-60", intake.PullRequestOpened{Repo: pullA.Repo, Number: 60,
				Branch: branchB, Base: "main", HeadSHA: "head-b2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
			if pr := pullRequestsOf(t, f.pool, f.issue.Key)[60]; pr.Branch != branchB || pr.State != record.PullRequestOpen {
				t.Fatalf("pull request #60 = %+v, want it open on B's branch %q", pr, branchB)
			}
			result, err = factAnswered(t, f.pool, f.engine, "merged-60", intake.PullRequestMerged{Repo: pullA.Repo, Number: 60,
				HeadSHA: "head-b2", MergeSHA: "merge-b", Base: "main", MergedAt: stepClock.Add(3 * time.Hour)})
			b = tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
			at := issueAt(t, f.pool, f.issue.Key)
			t.Logf("after #60 merged to main: error %v; refusal %+v; issue in %s; B = state %s, place %+v, wait %q, passed head %q, joined head %q",
				err, result.Refusal, at, b.State, b.Place, b.StepWait, b.PassedHead, b.JoinedHead)
			if err != nil || at == phase.Merging || at == phase.Planning || b.State == record.TaskRunning {
				t.Fatalf("after B's own pull request merged to main: error %v; the issue stands in %s and B is %s at %+v (wait %q, passed head %q); want the issue past merging",
					err, at, b.State, b.Place, b.StepWait, b.PassedHead)
			}
		})
	}
}

// completionAnswered applies the completion fact under id as the completion route does
// (completeRaw: the workflow core's runner over the engine), but answers its error rather than
// failing the test on it.
func completionAnswered(t *testing.T, f *attestationFixture, id string, fact intake.HandoffComplete) (intake.Result, error) {
	t.Helper()
	bootBefore(t, f.pool, f.engine)
	return intake.ApplyFact(context.Background(), testpg.ForProject(f.pool), "api", id, fact, completion(f.pool, f.engine, id), f.engine, admissionStub{})
}

// factAnswered applies fact under id as applyFactsRaw does, but answers its error rather than
// failing the test on it.
func factAnswered(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	return intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
}
