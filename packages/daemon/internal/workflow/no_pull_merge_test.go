package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements; B, the task that merges, needs A and implements nothing: its one step is the
// tester's, and Legion opens its pull request (plan/validate_steps.go). A's implementer passes A,
// so B starts and its join is queued. A person merges A's pull request into main before that join
// ends, so B's branch, made at A's head, holds nothing main lacks, and the outbox opens no pull
// request for B (daemon/outbox_task_branch.go's openTaskPullRequest, which returns without one
// where the branch is not ahead of its base). B's join ends, its tester passes A, and the read of
// B's head stands. B must not then stand at its merge with no pull request and a merger owed, a
// merge no event can end: its work is on main already, so it passes its merge as merged.
//
// The test drives every step through the engine but the outbox's GitHub work: B's pull request row
// is deleted as the state openTaskPullRequest leaves (no pull request opened), and the join's end
// is applied as the outbox applies it (joinsEndAll).
func TestATaskThatMergesWithNoPullRequestBecauseItsWorkIsOnMainDoesNotStandAtItsMerge(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	// The outbox opens no pull request on a branch that holds nothing its base lacks.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, f.pulls["b"].Repo, f.pulls["b"].Number)
	})
	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	pullA := f.pulls["a"]
	mustTake(t, "a person's merge of A's pull request into main", applyFactsRaw(t, f.pool, f.engine)("merged-a", intake.PullRequestMerged{
		Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
	joinsEndAll(t, f.pool, f.engine)
	deliverStart(t, f.pool, f.issue.Key, "b", claim.RoleTester)
	// B's branch holds A's head and nothing of its own, so its tester reports at that head.
	tested := completedBy(t, f.issue.Key, claim.RoleTester, "test-b", "b", "pass")
	tested.Commit, tested.HandoffRecord = "head-a", "b-tested"
	tested.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", claim.RoleTester).Entry.Entry
	mustTake(t, "B's tester passing A", applyFactsRaw(t, f.pool, f.engine)("b-tested", tested))
	if read, queued := f.queuedRead("b"); queued {
		f.answerRead(read, "head-a", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", record.HeadReadKey("b"): "head-a"})
	}
	b := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
	at := issueAt(t, f.pool, f.issue.Key)
	var own *record.PullRequest
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("b")
		own, err = f.engine.store.PullRequestRowOfTask(t.Context(), tx, row.ID)
		return err
	})
	mergers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "b"))
	t.Logf("after B's pass: issue in %s; B = state %s, place %+v, wait %q, passed head %q; B's own pull request %+v; merger starts of B queued %d",
		at, b.State, b.Place, b.StepWait, b.PassedHead, own, mergers)
	if b.State == record.TaskRunning && b.Place.Kind == record.PlaceMerge && own == nil && mergers > 0 {
		t.Fatalf("B stands at its merge %+v with no pull request and %d merger starts owed: no event can end that merge", b.Place, mergers)
	}
}
