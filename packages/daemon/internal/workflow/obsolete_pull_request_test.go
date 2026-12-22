package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// pullRequestCloseRows counts the outbox rows of the kind an earlier release queued to close pull
// requests itself. The daemon writes no pull request (spec R12 of dispatch://INFRA-3570/spec), so
// it queues none.
func pullRequestCloseRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'task_pull_requests_close'`).Scan(&rows); err != nil {
		t.Fatalf("count the rows that close pull requests: %v", err)
	}
	return rows
}

// obsoleteNotices is each pr-obsolete notice key's architect holds, by the pull request it names
// first.
func obsoleteNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return noticesOf(t, pool, key, "pr-obsolete")
}

// The merge of the task that merges closes no other task's pull request. Legion tells the owner
// of each other task's pull request still open, once, naming it and the merge, and the owner
// decides whether to close it. One a person closed before the merge gets no notice.
//
// The fault it catches is the daemon's close of the other tasks' pull requests at the merge (its
// control: the pull request already closed, which the old close also skipped).
func TestTheMergeTellsTheOwnerOfEachOtherOpenTaskPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		closed45 bool
		want     []string
	}{
		{name: "both still open", want: []string{"sjawhar/legion#45", "sjawhar/legion#46"}},
		{name: "one closed before the merge", closed45: true, want: []string{"sjawhar/legion#46"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := mergesAfterTwo(t)
			if tc.closed45 {
				mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
			}
			mustTake(t, "the merge of #42", apply("merged-42", ownMergedFact()))
			if rows := pullRequestCloseRows(t, pool); rows != 0 {
				t.Fatalf("after the merge of #42 the outbox holds %d rows that close pull requests, want none: the daemon writes no pull request", rows)
			}
			told := obsoleteNotices(t, pool, "LEGION-208")
			if len(told) != len(tc.want) {
				t.Fatalf("after the merge of #42 the architect holds pr-obsolete %+v, want one for each of %v", told, tc.want)
			}
			for _, name := range tc.want {
				naming := 0
				for _, notice := range told {
					if strings.Contains(notice.Reason, name) && strings.Contains(notice.Reason, "sjawhar/legion#42") && notice.Role == claim.RoleArchitect {
						naming++
					}
				}
				if naming != 1 {
					t.Fatalf("pr-obsolete %+v, want the architect told once that %s is still open after sjawhar/legion#42 merged", told, name)
				}
			}
		})
	}
}

// A plan version that removes a task closes none of its pull requests. Legion tells the owner of
// the removed task's open pull request, once, naming it and the version, and the owner closes it.
// A removed task with no pull request gets no notice.
//
// The fault it catches is the daemon's close of a removed task's pull request (its control: a
// removed task with none, which the old close also skipped).
func TestAVersionThatRemovesATaskTellsTheOwnerOfItsOpenPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		opened bool
	}{
		{name: "the removed task's pull request is open", opened: true},
		{name: "the removed task has no pull request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskStopped, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208")
			var bBranch string
			seedRecord(t, pool, func(tx pgx.Tx) (err error) {
				bBranch, err = record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, "b"))
				return err
			})
			if tc.opened {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 2,
					Branch: bBranch, Base: "main", HeadSHA: "head-b", Failing: []string{}})
			}
			apply := applyFacts(t, pool, engine)
			mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "a", "", []string{"tester:a"}), keyed(t, "z", "", []string{"reviewer:z"}, "a"))))
			if rows := pullRequestCloseRows(t, pool); rows != 0 {
				t.Fatalf("after version 2 removed b the outbox holds %d rows that close pull requests, want none: the daemon writes no pull request", rows)
			}
			told := obsoleteNotices(t, pool, root.Key)
			if !tc.opened {
				if len(told) != 0 {
					t.Fatalf("version 2 removed b, which has no pull request, and the architect holds pr-obsolete %+v, want none", told)
				}
				return
			}
			if len(told) != 1 || told[0].Role != claim.RoleArchitect || !strings.Contains(told[0].Reason, "sjawhar/legion#2") ||
				!strings.Contains(told[0].Reason, "version 2") || !strings.Contains(told[0].Reason, `"b"`) {
				t.Fatalf("after version 2 removed b the architect holds pr-obsolete %+v, want one naming task \"b\", sjawhar/legion#2 and version 2", told)
			}
		})
	}
}
