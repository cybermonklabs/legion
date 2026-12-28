package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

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
			ranBefore(t, f.pool, f.issue.Key, f.issue.Generation, "b", "planner-b")
			ownB := f.pulls["b"]
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return record.NewStore().DeletePullRequest(t.Context(), tx, ownB.Repo, ownB.Number)
			})
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			pullA := f.pulls["a"]
			mustTake(t, "a person's merge of A's pull request into main", apply("merged-a", intake.PullRequestMerged{
				Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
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
			mustTake(t, "a person's pull request #60 of B's branch onto main", apply("opened-60", intake.PullRequestOpened{Repo: ownB.Repo, Number: 60,
				Branch: ownB.Branch, Base: "main", HeadSHA: "head-b2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
			result, err = factAnswered(t, f.pool, f.engine, "merged-60", intake.PullRequestMerged{Repo: ownB.Repo, Number: 60,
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

func completionAnswered(t *testing.T, f *attestationFixture, id string, fact intake.HandoffComplete) (intake.Result, error) {
	t.Helper()
	bootBefore(t, f.pool, f.engine)
	return intake.ApplyFact(context.Background(), testpg.ForProject(f.pool), "api", id, fact, completion(f.pool, f.engine, id), f.engine, admissionStub{})
}

func factAnswered(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	return intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
}
