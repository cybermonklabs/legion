package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func assertTaskBranch(t *testing.T, pool *pgxpool.Pool, key, task, branch string) {
	t.Helper()
	if got := taskBranch(t, pool, key, task); got != branch {
		t.Fatalf("task %s of %s holds the branch %q, not %s", task, key, got, branch)
	}
}

func giveTaskBranch(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string) string {
	t.Helper()
	var branch string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		branch, err = records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, key, generation, task))
		return err
	})
	return branch
}

func taskBranch(t *testing.T, pool *pgxpool.Pool, key, task string) string {
	t.Helper()
	var row record.PlanTask
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s to read the branch of task %s: %v", key, task, err)
		}
		stored, err := records.Plan(t.Context(), tx, key, issue.Generation)
		if err != nil {
			return err
		}
		var ok bool
		if row, ok = stored.TaskOf(task); !ok {
			return fmt.Errorf("the plan of %s at generation %d holds no task %s", key, issue.Generation, task)
		}
		return nil
	})
	if row.Branch == "" {
		t.Fatalf("task %s of %s holds no branch: it has not started, and a task takes its branch at its start", task, key)
	}
	return row.Branch
}

func pullRequestsOf(t *testing.T, pool *pgxpool.Pool, key string) map[int]record.PullRequest {
	t.Helper()
	var prs []record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		prs, err = record.NewStore().TaskPullRequests(t.Context(), tx, key)
		return err
	})
	byNumber := make(map[int]record.PullRequest, len(prs))
	for _, pr := range prs {
		byNumber[pr.Number] = pr
	}
	return byNumber
}

func assertOtherRowsKept(t *testing.T, what string, number int, before, after map[int]record.PullRequest) {
	t.Helper()
	for other, was := range before {
		if other == number {
			continue
		}
		if now, ok := after[other]; !ok || !reflect.DeepEqual(now, was) {
			t.Fatalf("after %s the row of #%d (held: %t) is %+v, want it unchanged, %+v: a fact of #%d writes its own row and leaves the other task's as it was",
				what, other, ok, now, was, number)
		}
	}
}

func TestAFactOfThePullRequestOnTheIssuesBranchReachesTheTaskThatHoldsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch string
	}{
		{"a's row names the issue's branch", "legion/LEGION-208"},
		{"a's row names no branch, as a task started at the release", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			assertTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208")
			assertTaskBranch(t, pool, root.Key, "b", "legion/LEGION-208.b")
			if tc.branch == "" {
				if _, err := pool.Exec(t.Context(), `update plan_tasks set branch = '' where issue = $1 and generation = $2 and task = 'a'`,
					root.Key, int64(root.Generation)); err != nil {
					t.Fatalf("leave task a of %s with no branch on its row: %v", root.Key, err)
				}
			}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
				Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
			apply := applyFacts(t, pool, engine)

			seeded := pullRequestsOf(t, pool, root.Key)
			mustTake(t, "the settlement of #42", apply("settled", settledAt("head", 1, "unit")))
			body := toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")
			assertRoleMessages(t, pool, root.Key, []record.RoleMessage{
				{Role: roleToken(t, claim.RoleArchitect), Body: body},
				{Role: roleToken(t, claim.RoleReviewer), Body: body},
				{Role: roleToken(t, claim.RoleImplementer), Body: body},
			})
			settled := pullRequestsOf(t, pool, root.Key)
			assertOtherRowsKept(t, "the settlement of #42", 42, seeded, settled)

			changes := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "changes_requested", CommitID: "head",
				Author: "a-writer", AuthorCanWrite: true, Body: "rename it", SubmittedAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)}
			mustTake(t, "the request for changes on #42", apply("changes", changes))
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "z", record.TaskWaiting, record.TaskPlace{})
			reviewed := pullRequestsOf(t, pool, root.Key)
			if got := reviewed[42].ReviewSeen; got.ID != changes.ID || !got.SubmittedAt.Equal(changes.SubmittedAt) {
				t.Fatalf("#42 has seen the review %+v, want review %d of %s: the request for changes is recorded on its own row", got, changes.ID, changes.SubmittedAt)
			}
			assertOtherRowsKept(t, "the request for changes on #42", 42, settled, reviewed)
		})
	}
}

// the issue's branch, which it took as the first task to start; z needs all three and waits. The
// issue stands in reviewing, b's phase. A CI settlement of a's head is told to a's tester, the
// implementer whose code it ran on and the architect, each message naming a's pull request and
// head, and never to b's reviewer. A person's request for changes on b's pull request returns b to
// its implementer's step and leaves a testing. A request for changes on c's pull request is
// recorded on c's row and moves no task. Each fact writes its own pull request's row and leaves the
// other two as they were.
func TestAReviewOfOneTasksPullRequestMovesThatTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a", "b", "c")
	apply := applyFacts(t, pool, engine)

	seeded := pullRequestsOf(t, pool, root.Key)
	mustTake(t, "the settlement of a's head", apply("a-settled", intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 44, HeadSHA: "head-a",
		CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 1}}, Generation: 1, Snapshot: "head-a-1", Failing: []string{"unit"}}))
	var told, want []string
	for _, message := range roleMessagesOf(t, pool, root.Key) {
		if !strings.Contains(message.Body, "sjawhar/legion#44") || !strings.Contains(message.Body, "head-a") {
			t.Fatalf("the settlement of a's head sent %q, want each message to name a's pull request sjawhar/legion#44 at head-a", message.Body)
		}
		told = append(told, message.Role)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer} {
		want = append(want, roleToken(t, role))
	}
	if !slices.Equal(told, want) {
		t.Fatalf("the settlement of a's head was told to %q, want %q: a's tester, its implementer and the architect, never b's reviewer", told, want)
	}
	settled := pullRequestsOf(t, pool, root.Key)
	assertOtherRowsKept(t, "the settlement of a's head", 44, seeded, settled)

	changes := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 45, ID: 1, State: "changes_requested", CommitID: "head-b",
		Author: "a-writer", AuthorCanWrite: true, Body: "rename it", SubmittedAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)}
	mustTake(t, "the request for changes on b's pull request", apply("b-changes", changes))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	reviewed := pullRequestsOf(t, pool, root.Key)
	assertOtherRowsKept(t, "the request for changes on b's pull request", 45, settled, reviewed)

	done := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 46, ID: 2, State: "changes_requested", CommitID: "head-c",
		Author: "a-writer", AuthorCanWrite: true, Body: "rename it too", SubmittedAt: time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)}
	mustTake(t, "the request for changes on c's pull request", apply("c-changes", done))
	last := pullRequestsOf(t, pool, root.Key)
	if got := last[46].ReviewSeen; got.ID != done.ID || !got.SubmittedAt.Equal(done.SubmittedAt) {
		t.Fatalf("c's pull request has seen the review %+v, want review %d of %s: a fact of a done task's pull request is recorded", got, done.ID, done.SubmittedAt)
	}
	assertOtherRowsKept(t, "the request for changes on c's pull request", 46, reviewed, last)
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "c", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
}

func assertOpen(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, after string) {
	t.Helper()
	if issue := issueOf(t, pool, engine, key); issue.Phase == phase.Done || issue.Status == "done" {
		t.Fatalf("after %s %s stands in %s at status %s, want it open: no fact of a stopped task's pull request closes it", after, key, issue.Phase, issue.Status)
	}
}

// a needs b, so a is the plan's one task that merges (record.StoredPlan.MergingTask). b, the first
// task to start, holds the issue's branch and its pull request #42; a, which starts once b is done,
// holds legion/LEGION-208.a and its pull request #45.
//   - b stopped at its review while a waits on it: a person's request for changes on #42, a push
//   - a stopped at its merge, b done: the merge of #45 moves the issue into verifying, at status
func TestAStoppedTasksPullRequestMovesNoTaskAndItsMergeIsTheIssuesMerge(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	seed := func(t *testing.T, a, b planTask, standing phase.Phase) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, standing)
		seedTasks(t, pool, root.Key, root.Generation, a, b)
		assertTaskBranch(t, pool, root.Key, "b", claim.IssueBranch(root.Key))
		return pool, engine, applyFacts(t, pool, engine)
	}
	aMerges := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}}
	bReviews := planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, place: stepPlace(2)}

	t.Run("b stopped at its review", func(t *testing.T) {
		t.Parallel()
		a, b := aMerges, bReviews
		a.state, b.state = record.TaskWaiting, record.TaskStopped
		pool, engine, apply := seed(t, a, b, phase.Reviewing)
		for _, fact := range []struct {
			what string
			fact intake.Fact
		}{
			{"a person's request for changes on #42", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "changes_requested",
				CommitID: "head", Author: "a-writer", AuthorCanWrite: true, Body: "rename it", SubmittedAt: at}},
			{"a push to #42's head", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: "head", After: "head2",
				Pusher: "a-writer", Sender: "a-writer"}},
			{"the merge of #42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-b", HeadSHA: "head2"}},
		} {
			mustTake(t, fact.what, apply(fact.what, fact.fact))
			tasks := tasksOf(t, pool, engine, "LEGION-208")
			assertTask(t, tasks, "a", record.TaskWaiting, record.TaskPlace{})
			assertTask(t, tasks, "b", record.TaskStopped, stepPlace(2))
			assertOpen(t, pool, engine, "LEGION-208", fact.what)
		}
	})

	t.Run("a stopped at its merge", func(t *testing.T) {
		t.Parallel()
		a, b := aMerges, bReviews
		a.state, a.place, b.state = record.TaskStopped, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone
		pool, engine, apply := seed(t, a, b, phase.Merging)
		assertTaskBranch(t, pool, "LEGION-208", "a", "legion/LEGION-208.a")
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 45,
			Branch: "legion/LEGION-208.a", HeadSHA: "head-a", Failing: []string{}})
		mustTake(t, "the merge of #45", apply("merged-45", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-a", HeadSHA: "head-a"}))
		if issue := issueOf(t, pool, engine, "LEGION-208"); issue.Phase != phase.Verifying || issue.Status != "testing" {
			t.Fatalf("after the merge of #45 LEGION-208 stands in %s at status %s, want verifying at status testing: the merge of the task that merges is the issue's merge though the task was stopped at its merge, and its close waits",
				issue.Phase, issue.Status)
		}
		if got := tasksOf(t, pool, engine, "LEGION-208")["a"]; got.State != record.TaskDone {
			t.Fatalf("after the merge of #45 task a is %s at %+v, want done", got.State, got.Place)
		}
	})
}

func TestASettlementOfOneTasksPullRequestWakesThatTaskAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		settled intake.PullRequestChecks
		woke    claim.Role
	}{
		{name: "the settlement of a's pull request", settled: settlement("head1", "build"), woke: claim.RoleArchitect},
		{name: "the settlement of b's pull request", settled: intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 45, HeadSHA: "head-b",
			Generation: 1, Snapshot: "head-b-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{"build"}}, woke: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
				seedTasks(t, pool, "LEGION-208", wakeIssueGeneration,
					planTask{id: "a", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"implementer-2", ""}, state: record.TaskRunning, place: stepPlace(2)},
					planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
					planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			})
			assertTaskBranch(t, rig.pool, "LEGION-208", "a", "legion/LEGION-208")
			assertTaskBranch(t, rig.pool, "LEGION-208", "b", "legion/LEGION-208.b")
			seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 45,
				Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
			var woke []claim.Token
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				woke, err = rig.engine.wakeOnSettlement(ctx, tx, tc.settled)
				return err
			}); err != nil {
				t.Fatalf("wake on %s: %v", tc.name, err)
			}
			if want := []claim.Token{wakeToken(t, tc.woke)}; !slices.Equal(woke, want) {
				t.Fatalf("%s woke %v, want %v alone: a settlement wakes the steps of its own task and no other task's", tc.name, woke, want)
			}
		})
	}
}

func TestASettlementTellsItsOwnTasksAgentsOfTheSameRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stopped  bool
		released bool
	}{
		{name: "the running reviewer is told"},
		{name: "the stopped reviewer is told", stopped: true},
		{name: "the woken reviewer is excluded", released: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := record.TaskRunning
			if tc.stopped {
				state = record.TaskStopped
			}
			rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
				seedTasks(t, pool, "LEGION-208", wakeIssueGeneration,
					planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-a", "reviewer-a"}, state: state, place: stepPlace(2)},
					planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-b", "reviewer-b"}, state: record.TaskRunning, place: stepPlace(2)})
			})
			assertTaskBranch(t, rig.pool, "LEGION-208", "a", "legion/LEGION-208")
			assertTaskBranch(t, rig.pool, "LEGION-208", "b", "legion/LEGION-208.b")
			for place, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: role, StepTask: "b", StepPlace: place + 1,
					Claim: agentClaim(t, "LEGION-208", claim.Agent(string(role)+"-b")), Entry: 2})
			}
			reviewer := agentClaim(t, "LEGION-208", "reviewer-a")
			if tc.released {
				if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
					session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, $2, 'LEGION-208', 'LEGION-208', 'reviewer', 1, 'session-reviewer-a', '', 'suspended', 'released', $3, 0, 0, 0, 0)`,
					string(reviewer), wakeProjectToken(t), wakeIssueGeneration); err != nil {
					t.Fatalf("seed the released reviewer-a claim: %v", err)
				}
			}

			mustTake(t, "the settlement of a's pull request", rig.apply("a-settled", settlement("head1", "build")))

			body := toldBody("CI settled at head1: \"build\" failed")
			want := []record.RoleMessage{{Role: roleToken(t, claim.RoleArchitect), Body: body}}
			if !tc.released {
				want = append(want, record.RoleMessage{Role: string(reviewer), Body: body})
			}
			want = append(want, record.RoleMessage{Role: string(agentClaim(t, "LEGION-208", "implementer-a")), Body: body})
			assertRoleMessages(t, rig.pool, "LEGION-208", want)
			starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
			if tc.released {
				if len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Claim != reviewer {
					t.Fatalf("the settlement's starts = %+v, want reviewer-a's claim %s alone", starts, reviewer)
				}
			} else if len(starts) != 0 {
				t.Fatalf("the unwoken settlement's starts = %+v, want none", starts)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, "LEGION-208")
			assertTask(t, tasks, "a", state, stepPlace(2))
			assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
		})
	}
}
