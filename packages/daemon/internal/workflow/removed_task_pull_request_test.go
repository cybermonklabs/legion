package workflow

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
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

// A task that a later version removes closes its pull request by number, and its row goes in the
// version's transaction. Task a runs its tester's step on the issue's branch the fixture gives it,
// b stopped before its first step with its open pull request #2 on its own branch, and z, the
// task that merges, waits on both. Version 2 removes b: one row closes #2 with the comment
// `Task b was removed from the plan.`, and the record holds no row of #2. Version 3 re-adds b
// and tells the architect about #2. A late close or reopen of #2 moves no task.
//
// Without closing and retiring #2 during removal, it stays on the record or its reopen writes
// it back. Without saving the pull request number, the re-add cannot tell the owner about #2.
func TestARemovedTaskClosesItsPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskStopped},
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
	want := record.TaskPullRequestsClose{Generation: root.Generation, Numbers: []int{2}, Comment: "Task b was removed from the plan."}
	if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, []record.TaskPullRequestsClose{want}) {
		t.Fatalf("the rows that close pull requests after version 2 removed b = %+v, want the one %+v", closes, want)
	}
	if rows := pullRequestRows(t, pool, 2); rows != 0 {
		t.Fatalf("the record holds %d rows of b's pull request #2 after version 2 removed b, want none", rows)
	}

	readd := laterVersion(t, root.Key, root.Generation, 3,
		aBlock, keyed(t, "b", "", []string{"implementer:b"}), keyed(t, "z", "", []string{"reviewer:z"}, "a", "b"))
	mustTake(t, "re-add b", apply("version-3", readd))
	mustTake(t, "replay version 3", apply("version-3-again", readd))
	requireReaddNotice(t, pool, root.Key, bBranch, "pull request #2")
	closeOf2 := func(id string, at time.Time) {
		t.Helper()
		tasks, rows := tasksOf(t, pool, engine, root.Key), outboxRowsOf(t, pool, root.Key)
		mustTake(t, "the close of #2", apply(id, intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 2, HeadSHA: "head-b", UpdatedAt: at}))
		if now := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(now, tasks) {
			t.Fatalf("the tasks of %s after the close of #2:\n %+v\nwant them as they stood:\n %+v", root.Key, now, tasks)
		}
		if _, found := tasks["b"]; !found {
			t.Fatal("version 3 did not re-add task b")
		}
		if got := pullRequestRows(t, pool, 2); got != 0 {
			t.Fatalf("the record holds %d rows of #2 after its close, want none", got)
		}
		if now := outboxRowsOf(t, pool, root.Key); now != rows {
			t.Fatalf("%s holds %d outbox rows after the close of #2, want the %d it held before", root.Key, now, rows)
		}
	}
	closeOf2("closed-2", time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC))
	mustTake(t, "the reopen of the retired #2", apply("reopened-2", intake.PullRequestOpened{
		Repo: "sjawhar/legion", Number: 2, Branch: bBranch, Base: "main", HeadSHA: "head-b",
		Reopened: true, UpdatedAt: time.Date(2026, 11, 17, 9, 1, 0, 0, time.UTC),
	}))
	if rows := pullRequestRows(t, pool, 2); rows != 0 {
		t.Errorf("the record holds %d rows of retired pull request #2 after its reopen, want none", rows)
	}
	closeOf2("closed-2-again", time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC))
}

// A removal must not erase a run or a started place. The run has no started place;
// the started place has no run, so neither evidence source can stand in for the other.
func TestRegisterPlanTellsTheArchitectAboutTheWorkOfARemovedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		run     bool
		started bool
		unkept  bool
		work    []string
	}{
		{name: "step run", run: true, work: []string{"run of step 1"}},
		{name: "started place without a run", started: true, work: []string{"started"}},
		{name: "recorded run and unkept commits", run: true, unkept: true, work: []string{"run of step 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			a := planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)}
			b := planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskStopped}
			if tc.started {
				b.place = stepPlace(1)
			}
			z := planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting}
			seedTasks(t, pool, root.Key, root.Generation, a, b, z)
			if tc.run {
				seedRun(t, pool, root.Key, root.Generation, "b", 1, wakeTokenOf(t, root.Key, claim.RoleImplementer), false)
			}
			apply := applyFacts(t, pool, engine)
			aBlock := keyed(t, "a", "", a.steps)
			mustTake(t, "remove b", apply("remove-b", laterVersion(t, root.Key, root.Generation, 2,
				aBlock, keyed(t, "z", "", z.steps, "a"))))
			fact := laterVersion(t, root.Key, root.Generation, 3, aBlock, keyed(t, "b", "", b.steps), keyed(t, "z", "", z.steps, "a", "b"))
			const branch = "legion/LEGION-208.b"
			work := tc.work
			if tc.unkept {
				head, commit := strings.Repeat("a", 40), strings.Repeat("b", 40)
				fact.Readded = map[string]intake.PlanRefRead{branch: {
					ReaddedRef: record.ReaddedRef{Head: head, Start: strings.Repeat("c", 40)}, Unkept: []string{commit},
				}}
				work = append(work, head, commit)
			}
			mustTake(t, "re-add b", apply("readd-b", fact))
			mustTake(t, "replay the version", apply("readd-b-again", fact))
			requireReaddNotice(t, pool, root.Key, branch, work...)
			if _, found := tasksOf(t, pool, engine, root.Key)["b"]; !found {
				t.Fatal("the accepted plan did not re-add task b")
			}
		})
	}
}

func requireReaddNotice(t *testing.T, pool *pgxpool.Pool, issue, branch string, work ...string) {
	t.Helper()
	notices := noticesOfKind(t, pool, issue, record.TaskRefKeptNotice)
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("notices = %+v, want one for the architect", notices)
	}
	reason := notices[0].Reason
	for _, want := range append([]string{"task b", branch, "refs/tags/legion-cancelled/<work-id>/<head>", "transfer"}, work...) {
		if !strings.Contains(reason, want) {
			t.Errorf("notice %q does not name %q", reason, want)
		}
	}
}

// A late open of pull request #2 must not claim the re-added b while it waits for a.
// If pull request attribution counted predicted branches as assigned, it would record #2 for b.
func TestAnUnassignedTaskDoesNotClaimAnOldPullRequestOnItsPredictedBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
		planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208")
	apply := applyFacts(t, pool, engine)
	a := keyed(t, "a", "", []string{"tester:a"})
	mustTake(t, "version 2 removes b", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		a, keyed(t, "z", "", []string{"reviewer:z"}, "a"))))
	const branch = "legion/LEGION-208.b"
	readd := laterVersion(t, root.Key, root.Generation, 3,
		a, keyed(t, "b", "", []string{"implementer:b"}, "a"), keyed(t, "z", "", []string{"reviewer:z"}, "b"))
	// Registration found no ref and no open pull request on b's branch.
	readd.Readded = map[string]intake.PlanRefRead{branch: {}}
	mustTake(t, "version 3 adds b behind a", apply("version-3", readd))
	waiting := tasksOf(t, pool, engine, root.Key)["b"]
	if waiting.State != record.TaskWaiting || waiting.Branch != "" {
		t.Fatalf("new task b = %+v, want an unassigned task waiting on a", waiting)
	}
	mustTake(t, "late first open of #2", apply("opened-2", intake.PullRequestOpened{
		Repo: "sjawhar/legion", Number: 2, Branch: branch, Base: "main", HeadSHA: "head-from-old-task",
		UpdatedAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC),
	}))
	if got := pullRequestRows(t, pool, 2); got != 0 {
		t.Errorf("the record holds %d rows of old #2 before the new task acquires the branch; want none", got)
	}
}

// The row of a removed task's pull request goes whatever its state, so no task reads it as its
// own. Task a holds the issue's branch, where its pull request #42 is open or
// closed, and stopped at its implementer's step; b runs its tester's step on its own branch;
// z, the task that merges, waits on both, with no branch yet. Version 2 removes a: #42's row goes,
// so neither z's pull request nor the issue's merge reads #42, and the open #42 alone is closed,
// with the comment `Task a was removed from the plan.`.
//
// This catches leaving a's pull request row behind or treating it as z's before z has a branch.
func TestARemovedTasksPullRequestOnTheIssuesBranchIsNoWaitingTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state  record.PullRequestState
		closes []record.TaskPullRequestsClose
	}{
		{record.PullRequestOpen, []record.TaskPullRequestsClose{{Generation: 1, Numbers: []int{42}, Comment: "Task a was removed from the plan."}}},
		{record.PullRequestClosed, []record.TaskPullRequestsClose{}},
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
			if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, tc.closes) {
				t.Fatalf("the rows that close pull requests after version 2 removed a = %+v, want %+v", closes, tc.closes)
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

func TestAVersionThatReplacesThePlansOneTaskAsksTheArchitectToCloseItsPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: plan.DefaultTask, steps: []string{"implementer:default"}, agents: []claim.Agent{"impl-default"}, state: record.TaskRunning, place: stepPlace(1)})
	var branch string
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		branch, err = record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, plan.DefaultTask))
		return err
	})
	if branch != claim.IssueBranch(root.Key) {
		t.Fatalf("default's branch = %q, want the issue's own, %s", branch, claim.IssueBranch(root.Key))
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: branch, Base: "main", HeadSHA: "head-default", Failing: []string{}})
	apply := applyFacts(t, pool, engine)
	if result := apply("stop-default", ownersStop(t, root, plan.DefaultTask)); result.Refusal != nil {
		t.Fatalf("the owner's stop of default was refused: %+v", result.Refusal)
	}

	replacement := laterVersion(t, root.Key, root.Generation, 2, keyed(t, "y", "", []string{"implementer:y", "tester:y"}))
	mustTake(t, "version 2", apply("version-2", replacement))
	apply("version-2", replacement)
	if closes := pullRequestCloses(t, pool); len(closes) != 0 {
		t.Errorf("pull request closes after replacing default = %+v, want none", closes)
	}
	if notices := noticesOfKind(t, pool, root.Key, record.TaskRefKeptNotice); len(notices) != 1 ||
		notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, "#42") ||
		!strings.Contains(notices[0].Reason, "close") || !strings.Contains(notices[0].Reason, "if the work is done") {
		t.Errorf("notices after replacing default = %+v, want one asking the architect to have the agent close #42 if the work is done", notices)
	}
	if rows := pullRequestRows(t, pool, 42); rows != 0 {
		t.Fatalf("the record holds %d rows of #42 after version 2 replaced default, want none", rows)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		clear, _, err := record.NewStore().PullRequestOpening(t.Context(), tx, "sjawhar/legion", "", 42, root.Key, branch)
		if err == nil && !clear.RetiredTask {
			t.Error("the removed task's pull request #42 was not retired")
		}
		return err
	})
	tasks := tasksOf(t, pool, engine, root.Key)
	if y, ok := tasks["y"]; len(tasks) != 1 || !ok || y.State != record.TaskRunning || y.Branch != "legion/LEGION-208.y" {
		t.Fatalf("the tasks of %s after replacing x = %+v, want y alone on its own branch", root.Key, tasks)
	}
	if ofY := recordedPullRequestOf(t, pool, root.Key, "y"); ofY != nil {
		t.Fatalf("y's pull request after version 2 = %+v, want none", ofY)
	}
	var merge *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		merge, err = record.NewStore().MergePullRequest(t.Context(), tx, root.Key)
		return err
	})
	if merge != nil {
		t.Fatalf("the issue's merge after replacing default = %+v, want none", merge)
	}
}
