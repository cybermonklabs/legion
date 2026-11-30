package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rowsOfNumber is how many rows of pull request number the record holds, on any issue and branch.
func rowsOfNumber(t *testing.T, pool *pgxpool.Pool, number int) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from pull_requests where number = $1`, number).Scan(&rows); err != nil {
		t.Fatalf("count the rows of pull request #%d: %v", number, err)
	}
	return rows
}

// A pull request whose head is a branch of another repository than the one it is opened against -
// a fork's - is never an issue's, whatever its branch is named. The record holds no row of a fork's
// pull request on the branch a task of the plan holds, legion/LEGION-208.impl, nor on
// legion/LEGION-208 of an issue with no plan. The same open from a branch of the repository itself,
// its name spelt in another case, is recorded on each (the control). So is an open that names no
// repository for its head, as every open the release before decoded or recorded names none (a
// give-up replayed, a catch-up): it is recorded as it was before the rule.
//
// The fault it catches is a recorder that reads the branch alone, so the fork's pull request is
// recorded as the task's or the issue's, and the merge then acts on it (its control: the recorder
// without its rule of the head's repository), and a recorder that takes an open naming no head
// repository for a fork's, so the opens of the release before go unrecorded.
func TestAPullRequestFromAForkIsNeverRecorded(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, branch, headRepo string
		plan                   bool
		rows                   int
	}{
		{name: "a fork's on the branch a task holds", branch: "legion/LEGION-208.impl", headRepo: "someone/legion", plan: true},
		{name: "a fork's on the issue's branch of an issue with no plan", branch: "legion/LEGION-208", headRepo: "someone/legion"},
		{name: "the repository's own on the branch a task holds", branch: "legion/LEGION-208.impl", headRepo: "Sjawhar/Legion", plan: true, rows: 1},
		{name: "the repository's own on the issue's branch of an issue with no plan", branch: "legion/LEGION-208", headRepo: "Sjawhar/Legion", rows: 1},
		{name: "one naming no head repository on the issue's branch, as the release before decoded it", branch: "legion/LEGION-208", rows: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			if tc.plan {
				seedTasks(t, pool, root.Key, root.Generation,
					planTask{id: "design", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskDone, place: stepPlace(1)},
					planTask{id: "impl", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"design"},
						state: record.TaskRunning, place: stepPlace(1)})
				seedTaskBranch(t, pool, root.Key, "design", "legion/LEGION-208")
				seedTaskBranch(t, pool, root.Key, "impl", "legion/LEGION-208.impl")
			}
			opened := intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 9, Branch: tc.branch, Base: "main", HeadSHA: "head-9",
				HeadRepo: tc.headRepo, UpdatedAt: at}
			mustTake(t, "the open of #9", applyFacts(t, pool, engine)("opened-9", opened))
			if rows := rowsOfNumber(t, pool, 9); rows != tc.rows {
				t.Fatalf("the record holds %d rows of #9 on %s, its head in %q; want %d", rows, tc.branch, tc.headRepo, tc.rows)
			}
		})
	}
}
