package workflow

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// obsoleteLink is the link a pr-obsolete notice gives the pull request it names.
var obsoleteLink = regexp.MustCompile(`\[([^\]]+#\d+)\]\(https://github\.com/`)

// obsoleteTold is the pull request each pr-obsolete notice the outbox holds names, of any issue,
// sorted: the pull requests whose owner Legion told that they are no longer needed.
func obsoleteTold(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'reason' from outbox where kind = 'notice' and payload->>'kind' = 'pr-obsolete'`)
	var reasons []string
	if err == nil {
		reasons, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("read the pr-obsolete notices: %v", err)
	}
	told := []string{}
	for _, reason := range reasons {
		named := obsoleteLink.FindStringSubmatch(reason)
		if named == nil {
			t.Fatalf("a pr-obsolete notice names no pull request: %q", reason)
		}
		told = append(told, named[1])
	}
	slices.Sort(told)
	return told
}

// pullRequestRows is how many rows of pull_requests hold the pull request number.
func pullRequestRows(t *testing.T, pool *pgxpool.Pool, number int) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from pull_requests where number = $1`, number).Scan(&rows); err != nil {
		t.Fatalf("count the rows of pull request #%d: %v", number, err)
	}
	return rows
}

// recordedPullRequestOf is the pull request of task of key as the record reads it whole, nil for
// none.
func recordedPullRequestOf(t *testing.T, pool *pgxpool.Pool, key, task string) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil {
			return err
		}
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, key, issue.Generation, task))
		return err
	})
	return pr
}

// A task that a later version removes has its owner told that its open pull request is obsolete,
// and its row goes in the version's transaction. Task a runs its tester's step on the issue's
// branch, b stopped at its implementer's step with its open pull request #2 on its own branch, and
// z, the task that merges, waits on both. Version 2 removes b: one pr-obsolete notice names #2,
// and the record holds no row of #2. Version 3 adds b back: b is a new task, which starts on
// a second branch, one the generation gave to no task before. GitHub's close of #2,
// a second branch, one the generation gave to no task before. The owner's close of #2,
// moves no task, and writes no row of b and no outbox row; and once #3 is open, b's row holds #3.
//
// The fault it catches is a removed task's pull request left with its row in the record and its
// owner not told (its control: writeVersion without dropRemovedPullRequests, so no notice names #2
// and #2's row stands). A fact of #2 reaches b added back only where b also took #2's branch again, since a
// row is keyed by its branch and its task is read from that branch (record.PullRequest.Task); the
// generation gives a branch name once (record.Store.AssignTaskBranch). The row that reaches
// another task without that is the one on the issue's branch
// (TestARemovedTasksPullRequestOnTheIssuesBranchIsNoWaitingTasks).
func TestARemovedTasksOwnerIsToldOfItsPullRequest(t *testing.T) {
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
	if bBranch != "legion/LEGION-208.b" {
		t.Fatalf("b's branch = %q, want legion/LEGION-208.b", bBranch)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 2,
		Branch: bBranch, Base: "main", HeadSHA: "head-b", Failing: []string{}})
	apply := applyFacts(t, pool, engine)
	aBlock := keyed(t, "a", "", []string{"tester:a"})

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		aBlock, keyed(t, "z", "", []string{"reviewer:z"}, "a"))))
	if told := obsoleteTold(t, pool); !slices.Equal(told, []string{"sjawhar/legion#2"}) {
		t.Fatalf("the pull requests the owner was told are obsolete after version 2 removed b = %q, want #2", told)
	}
	if rows := pullRequestRows(t, pool, 2); rows != 0 {
		t.Fatalf("the record holds %d rows of b's pull request #2 after version 2 removed b, want none", rows)
	}

	mustTake(t, "version 3", apply("version-3", laterVersion(t, root.Key, root.Generation, 3,
		aBlock, keyed(t, "b", "", []string{"implementer:b"}), keyed(t, "z", "", []string{"reviewer:z"}, "a", "b"))))
	closeOf2 := func(id string, at time.Time, standing *record.PullRequest) {
		t.Helper()
		tasks, rows := tasksOf(t, pool, engine, root.Key), outboxRowsOf(t, pool, root.Key)
		mustTake(t, "the close of #2", apply(id, intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 2, HeadSHA: "head-b", UpdatedAt: at}))
		if now := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(now, tasks) {
			t.Fatalf("the tasks of %s after the close of #2:\n %+v\nwant them as they stood:\n %+v", root.Key, now, tasks)
		}
		if ofB := recordedPullRequestOf(t, pool, root.Key, "b"); !reflect.DeepEqual(ofB, standing) {
			t.Fatalf("b's pull request after the close of #2 = %+v, want it as it stood, %+v", ofB, standing)
		}
		if got := pullRequestRows(t, pool, 2); got != 0 {
			t.Fatalf("the record holds %d rows of #2 after its close, want none", got)
		}
		if now := outboxRowsOf(t, pool, root.Key); now != rows {
			t.Fatalf("%s holds %d outbox rows after the close of #2, want the %d it held before", root.Key, now, rows)
		}
	}
	closeOf2("closed-2", time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC), nil)
	again := tasksOf(t, pool, engine, root.Key)["b"]
	if again.State != record.TaskRunning || again.Branch != "legion/LEGION-208.b.2" {
		t.Fatalf("task b added back = %+v, want a new task running on legion/LEGION-208.b.2", again)
	}
	mustTake(t, "the open of #3", apply("opened-3", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 3, Branch: again.Branch,
		Base: "main", HeadSHA: "head-b2", UpdatedAt: time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)}))
	opened := recordedPullRequestOf(t, pool, root.Key, "b")
	if opened == nil || opened.Number != 3 || opened.State != record.PullRequestOpen {
		t.Fatalf("the pull request of b added back = %+v, want the open #3", opened)
	}
	closeOf2("closed-2-again", time.Date(2026, 11, 17, 11, 0, 0, 0, time.UTC), opened)
}

// The row of a removed task's pull request goes whatever its state, so no task reads it as its
// own. Task a holds the issue's branch, where its pull request #42 is open or
// closed, and stopped at its implementer's step; b runs its tester's step on its own branch;
// z, the task that merges, waits on both, with no branch yet. Version 2 removes a: #42's row goes,
// so neither z's pull request nor the issue's merge reads #42, and the owner is told of the open
// #42 alone.
//
// The fault it catches is a removed task's row on the issue's branch read as the pull request of a
// task that waits, since a task with no branch of its own holds the issue's branch while no task's
// row holds it (record.StoredPlan.TaskOfBranch), and so as the pull request of the issue's merge
// where that task merges (its controls: dropRemovedPullRequests with the notice but without the
// delete, where z reads #42 in both rows; and a delete of the open row alone, where z reads the
// closed #42).
func TestARemovedTasksPullRequestOnTheIssuesBranchIsNoWaitingTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state record.PullRequestState
		told  []string
	}{
		{record.PullRequestOpen, []string{"sjawhar/legion#42"}},
		{record.PullRequestClosed, []string{}},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			seedPR(t, pool, record.PullRequest{State: tc.state, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", HeadSHA: "head", Failing: []string{}})
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskStopped, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"tester:b"}, agents: []claim.Agent{"test-b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208")
			seedTaskBranch(t, pool, root.Key, "b", "legion/LEGION-208.b")
			apply := applyFacts(t, pool, engine)

			mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "b", "", []string{"tester:b"}), keyed(t, "z", "", []string{"reviewer:z"}, "b"))))
			if told := obsoleteTold(t, pool); !slices.Equal(told, tc.told) {
				t.Fatalf("the pull requests the owner was told are obsolete after version 2 removed a = %q, want %q", told, tc.told)
			}
			var merge *record.PullRequest
			seedRecord(t, pool, func(tx pgx.Tx) (err error) {
				merge, err = record.NewStore().MergePullRequest(t.Context(), tx, root.Key)
				return err
			})
			if ofZ := recordedPullRequestOf(t, pool, root.Key, "z"); ofZ != nil || merge != nil {
				t.Fatalf("after version 2 removed a, z's pull request = %+v and the issue's merge = %+v, want neither: #42 was a's", ofZ, merge)
			}
			if rows := pullRequestRows(t, pool, 42); rows != 0 {
				t.Fatalf("the record holds %d rows of a's pull request #42 after version 2 removed a, want none", rows)
			}
			if tasks := tasksOf(t, pool, engine, root.Key); len(tasks) != 2 || tasks["b"].Task != "b" || tasks["z"].Task != "z" {
				t.Fatalf("the tasks of %s after version 2 = %+v, want b and z", root.Key, tasks)
			}
		})
	}
}

// A version that replaces the stopped one task of a plan of one task keeps the issue's open pull
// request on legion/<KEY> open, and its row, as the task's own. Task x, an implementer's, runs on
// the issue's branch, the one its start gave it as the one task of a plan of one
// (record.Store.AssignTaskBranch), with its open pull request #42 there; its owner stops it, and
// version 2 gives task y in its place. No notice names #42, #42's row stands, y starts on
// that branch, and #42 is y's pull request and the issue's merge: the issue goes on on its
// branch and its pull request, as an issue of one task does whose version replaces its task.
//
// The fault it catches is a replacement that calls the one pull request of an issue of one task
// obsolete (its control: dropRemovedPullRequests telling of the pull request of every removed task,
// so one notice names #42 and its row goes).
func TestAVersionThatReplacesThePlansOneTaskKeepsItsPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "x", steps: []string{"implementer:x"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)})
	var branch string
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		branch, err = record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, "x"))
		return err
	})
	if branch != claim.IssueBranch(root.Key) {
		t.Fatalf("x's branch = %q, want the issue's own, %s", branch, claim.IssueBranch(root.Key))
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: branch, Base: "main", HeadSHA: "head-x", Failing: []string{}})
	apply := applyFacts(t, pool, engine)
	if result := apply("stop-x", ownersStop(t, root, "x")); result.Refusal != nil {
		t.Fatalf("the owner's stop of x was refused: %+v", result.Refusal)
	}

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, keyed(t, "y", "", []string{"implementer:y"}))))
	if told := obsoleteTold(t, pool); len(told) != 0 {
		t.Fatalf("the pull requests the owner was told are obsolete after version 2 replaced the one task x = %q, want none", told)
	}
	if rows := pullRequestRows(t, pool, 42); rows != 1 {
		t.Fatalf("the record holds %d rows of #42 after version 2 replaced x, want its one row", rows)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	if y, ok := tasks["y"]; len(tasks) != 1 || !ok || y.State != record.TaskRunning || y.Branch != branch {
		t.Fatalf("the tasks of %s after version 2 = %+v, want y alone, running on %s", root.Key, tasks, branch)
	}
	if ofY := recordedPullRequestOf(t, pool, root.Key, "y"); ofY == nil || ofY.Number != 42 || ofY.State != record.PullRequestOpen {
		t.Fatalf("y's pull request after version 2 = %+v, want the open #42", ofY)
	}
	var merge *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		merge, err = record.NewStore().MergePullRequest(t.Context(), tx, root.Key)
		return err
	})
	if merge == nil || merge.Number != 42 {
		t.Fatalf("the issue's merge after version 2 = %+v, want #42", merge)
	}
}
