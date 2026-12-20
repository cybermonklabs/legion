package workflow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// One defect for each failed task on main and its head there (INFRA-3570 spec v135, R7: "the
// defect names the task"): the key of a defect recorded from a fail of task x's work on main is the
// issue, its generation, x, x's own pull request (repo#number, empty where it has none) and x's head
// on main (the head its own pull request merged at, else its passed head: mainHead). So every fail
// of x's work at that head in that generation, from any step, run or attester, is one failure of one
// work and links to that defect, writing none; a later head of x on main is new work, and a fail of
// it is a new defect.
//
// M implements, is tested, then reviewed; its tester fails M, then its reviewer fails M. Where M's
// work is on main at one head, by its own pull request's merge or by its passed head on the base
// (with no own pull request at all in one case), the two fails give one defect, keyed as above.
// Where M's head on main moves between the fails, they give two.
//
// The fault it catches is a defect per report, per step or per text, under which the same failure of
// the same work is recorded twice; and, by the moved case, a key without the head, under which new
// work's failure is folded into an old defect.
func TestEveryFailOfATasksWorkOnMainSharesOneDefect(t *testing.T) {
	t.Parallel()
	const head, later = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name   string
		merged bool
		noPull bool
		moved  bool
	}{
		{name: "two steps fail M's merged work at its head: one defect", merged: true},
		{name: "two steps fail M's work on the base at its head: one defect", noPull: false},
		{name: "M on main by its passed head alone, with no own pull request: one defect, keyed with no pull request", noPull: true},
		{name: "M's head on main moves between the fails: two defects", moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "m", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"impl-m", "test-m", "rev-m"},
					state: record.TaskRunning, place: stepPlace(2)})
			pr := f.pulls["m"]
			pull := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
			pr.HeadSHA = head
			if tc.merged {
				pr.State = record.PullRequestMerged
			}
			seedPR(t, f.pool, pr)
			if tc.noPull {
				pull = ""
				seedRecord(t, f.pool, func(tx pgx.Tx) error { return f.engine.store.DeletePullRequest(t.Context(), tx, pr.Repo, pr.Number) })
			}
			onMainAt := func(at string) {
				t.Helper()
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", at); err != nil {
						return err
					}
					return f.engine.store.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "m", at, nil)
				})
				if !tc.merged {
					mustTake(t, "the read that the base holds "+at, applyFactsRaw(t, f.pool, f.engine)("base-"+at, intake.PassedHeadOnBase{
						Issue: f.issue.Key, Generation: 1, Task: "m", Head: at, Repo: f.issue.Repo, Base: f.issue.DefaultBranch}))
				}
			}
			onMainAt(head)
			fail := func(role claim.Role, agent claim.Agent, commit, report string) {
				t.Helper()
				deliverStart(t, f.pool, f.issue.Key, "m", role)
				fact := completedBy(t, f.issue.Key, role, agent, "m", "fail")
				fact.Commit, fact.HandoffRecord = commit, report
				fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", role).Entry.Entry
				if result := completeRaw(t, f.pool, f.engine, report, fact); result.Refusal != nil || result.Unspent {
					t.Fatalf("M's %s's fail of M = %+v (refusal %+v), want it taken", role, result, result.Refusal)
				}
			}
			fail(claim.RoleTester, "test-m", head, "m-test-failed")
			second, keys := head, []string{fmt.Sprintf("%s:1:m:%s:%s", f.issue.Key, pull, head)}
			if tc.moved {
				second = later
				onMainAt(later)
				keys = append(keys, fmt.Sprintf("%s:1:m:%s:%s", f.issue.Key, pull, later))
			}
			fail(claim.RoleReviewer, "rev-m", second, "m-review-failed")
			if defects := openDefectsOf(t, f); len(defects) != len(keys) {
				t.Fatalf("after the tester's and the reviewer's fails of M the open defects are %+v, want %d, one for each head of M on main", defects, len(keys))
			}
			if got := failureKeysOf(t, f); !slices.Equal(got, keys) {
				t.Fatalf("the defects' failure keys = %q, want %q", got, keys)
			}
		})
	}
}

// failureKeysOf is the failure key of each defect of the fixture's issue, oldest first, "" for none.
func failureKeysOf(t *testing.T, f *attestationFixture) []string {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), `select coalesce(failure_key, '') from defects where issue = $1 order by id`, f.issue.Key)
	if err != nil {
		t.Fatalf("read the failure keys: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the failure keys: %v", err)
	}
	return keys
}
