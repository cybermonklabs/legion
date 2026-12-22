package workflow

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// pullRequestCloses is each row of the outbox that closes pull requests (record.TaskPullRequestsClose),
// in the order it was queued.
func pullRequestCloses(t *testing.T, pool *pgxpool.Pool) []record.TaskPullRequestsClose {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 order by id`, string(record.OutboxKindTaskPullRequestsClose))
	var payloads [][]byte
	if err == nil {
		payloads, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	}
	if err != nil {
		t.Fatalf("read the rows that close pull requests: %v", err)
	}
	closes := make([]record.TaskPullRequestsClose, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &closes[i]); err != nil {
			t.Fatalf("decode a row that closes pull requests: %v", err)
		}
	}
	return closes
}

// mergesAfterTwo is the root standing in merging on a plan of three tasks: a needs b and c, so a
// is the task that merges, and stands at its merge, its pull request #42 on the issue's branch; b
// and c are done, b's pull request #45 open on b's own branch and c's #46 open on c's.
func mergesAfterTwo(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b", "c"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskDone},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	for task, number := range map[string]int{"b": 45, "c": 46} {
		branch := claim.IssueBranch(root.Key) + "." + task
		seedTaskBranch(t, pool, root.Key, task, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: number,
			Branch: branch, HeadSHA: "head-" + task, Failing: []string{}})
	}
	return pool, applyFacts(t, pool, noCheckEngine())
}

// closeOf is GitHub's close of pull request number of sjawhar/legion, minutes after linkedAt.
func closeOf(number, minutes int) intake.PullRequestClosed {
	return intake.PullRequestClosed{Repo: "sjawhar/legion", Number: number, HeadSHA: "head-" + map[int]string{45: "b", 46: "c"}[number],
		UpdatedAt: linkedAt.Add(time.Duration(minutes) * time.Minute)}
}

// An unmerged close is still an unmerged close after another task's merge.
func TestAPersonsCloseStillCountsAfterAnotherTaskMerges(t *testing.T) {
	t.Parallel()

	t.Run("a person's close after the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		mustTake(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		if closes := pullRequestCloses(t, pool); len(closes) != 0 {
			t.Fatalf("the merge of #42 queued a close of a sibling: %+v", closes)
		}
		mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
		if told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open"); len(told) != 1 {
			t.Fatalf("a person's close after the merge sent %+v, want one notice of the unmerged close", told)
		}
		mustTake(t, "a person's close of #46", apply("closed-46", closeOf(46, 3)))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 46); pr == nil || pr.State != record.PullRequestClosed {
			t.Fatalf("after the person's close of #46 the record holds %+v, want it closed", pr)
		}
	})

	t.Run("a person's close before the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
		told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open")
		if len(told) != 1 {
			t.Fatalf("a person's close of #45 sent pr-closed-others-open %+v, want one: #42 and #46 are still open", told)
		}
		for _, name := range []string{"sjawhar/legion#45", "sjawhar/legion#42", "sjawhar/legion#46"} {
			if !strings.Contains(told[0].Reason, name) {
				t.Fatalf("the notice of a person's close of #45 = %q, want it to name %s", told[0].Reason, name)
			}
		}
	})
}
