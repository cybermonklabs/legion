package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// taskBranchIssue is the issue whose plan each test of a task's branch stores.
var taskBranchIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
	Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A"}

// taskBranchRig is the executor of task_branch rows against a fake GitHub whose refs and commits are
// a real repository's, with the plan of taskBranchIssue stored.
type taskBranchRig struct {
	pool    *store.Pool
	records *record.Postgres
	github  *githubtest.GitRepo
	runner  *outbox
}

// plannedTask is a task of the stored plan: its id and the ids it needs. Each has one implementer
// step.
type plannedTask struct {
	id       string
	needs    []string
	stepType stepplan.Type
}

// plannedRows is the rows of version of the plan of taskBranchIssue that gives tasks, each waiting
// at no act with one implementer step.
func plannedRows(version int, tasks []plannedTask) ([]record.PlanTask, []record.PlanStep) {
	issue := taskBranchIssue
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		role, kind := "implementer", task.stepType
		if kind == "" {
			kind = stepplan.TypeImplementation
		} else if kind == stepplan.TypeReview {
			role = "reviewer"
		}
		rows = append(rows, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: version, BlockText: "Task " + task.id + ".",
			Needs: task.needs, State: record.TaskWaiting})
		steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1, Role: role, Type: kind})
	}
	return rows, steps
}

// newTaskBranchRig stores taskBranchIssue and its plan of tasks, gives each task its branch in the
// order of their ids as the start of tasks does (record.Store.AssignTaskBranch), and stands up the
// executor and the fake GitHub. Any request the fake does not serve fails the test. Each task stays
// waiting at no act: the executor reads no task's state or place. Production writes no such plan
// at this release: register_plan takes no plan of several tasks or with needs (plan.Supported),
// so no start queues a task_branch row yet.
func newTaskBranchRig(t *testing.T, tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	ctx := context.Background()
	rig := &taskBranchRig{pool: isolatedOutboxPool(t), records: record.NewStore(), github: githubtest.GitRepository(t, "acme", "widgets", "main")}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, tokens: roleTokens{}, project: "legion", githubAPI: api}
	putOutboxIssue(t, rig.pool, rig.records, taskBranchIssue)
	issue := taskBranchIssue
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	rows, steps := plannedRows(1, tasks)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		for _, task := range tasks {
			if _, err := rig.records.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, task.id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store the plan of %s: %v", issue.Key, err)
	}
	return rig
}

// taskAt is task id of the plan at generation, as its row holds it.
func (rig *taskBranchRig) taskAt(t *testing.T, generation uint64, id string) record.PlanTask {
	t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = rig.records.Plan(ctx, tx, taskBranchIssue.Key, generation)
		return err
	}); err != nil {
		t.Fatalf("read the plan of %s at generation %d: %v", taskBranchIssue.Key, generation, err)
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		t.Fatalf("the plan of %s at generation %d holds no task %s", taskBranchIssue.Key, generation, id)
	}
	return task
}

// task is the stored row of task id, at the issue's first generation.
func (rig *taskBranchRig) task(t *testing.T, id string) record.PlanTask {
	t.Helper()
	return rig.taskAt(t, taskBranchIssue.Generation, id)
}

// branch is the branch of task id, as its row holds it.
func (rig *taskBranchRig) branch(t *testing.T, id string) string {
	t.Helper()
	return rig.task(t, id).BranchOf(taskBranchIssue.Key)
}

// run executes the task_branch row of task id, at the issue's first generation, and fails the
// test where the executor answers an error.
func (rig *taskBranchRig) run(t *testing.T, id string) {
	t.Helper()
	if err := rig.attempt(id); err != nil {
		t.Fatalf("execute the branch row of task %s: %v", id, err)
	}
}

// attempt executes a new task_branch row of task id at the issue's first generation once, as a
// lane does, and answers what the executor answered. The row is then removed, so the next attempt
// is a row of its own, as a later start of the task queues one.
func (rig *taskBranchRig) attempt(id string) error {
	rowID, err := rig.queue(id)
	if err != nil {
		return err
	}
	ran := rig.execute(rowID)
	if _, err := rig.pool.Exec(context.Background(), `delete from outbox where id = $1`, rowID); err != nil {
		return err
	}
	return ran
}

// queue writes a task_branch row of task id at the issue's first generation into the outbox, as
// the workflow queues one, and answers its id.
func (rig *taskBranchRig) queue(id string) (int64, error) {
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskBranch{Generation: taskBranchIssue.Generation, Task: id}, time.Now())
	if err != nil {
		return 0, err
	}
	var rowID int64
	err = store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.Enqueue(ctx, tx, row); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select max(id) from outbox where issue = $1 and kind = $2`, row.Issue, string(row.Kind)).Scan(&rowID)
	})
	return rowID, err
}

// execute claims outbox row id, as a lane does, executes it once and settles it as a lane does: a
// row the executor finished is removed, and any other gives its lease back, due again at once,
// keeping what it wrote on itself. It answers what the executor answered.
func (rig *taskBranchRig) execute(id int64) error {
	ctx := context.Background()
	var row record.OutboxRow
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		claimed, ok, err := rig.records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
		if err == nil && !ok {
			err = fmt.Errorf("outbox row %d could not be claimed", id)
		}
		row = claimed
		return err
	}); err != nil {
		return err
	}
	ran := rig.runner.execute(ctx, row)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if ran == nil {
			return rig.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		}
		return rig.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, time.Now(), ran.Error(), nil)
	}); err != nil {
		return err
	}
	return ran
}

// serve points the executor at a fake GitHub that hands each request to intercept first: intercept
// answers it and says so, or leaves it to the fake's repository. intercept runs on the fake's
// goroutine, outside every transaction of the executor, so a failure there is reported, not fatal.
func (rig *taskBranchRig) serve(t *testing.T, intercept func(w http.ResponseWriter, r *http.Request) bool) {
	t.Helper()
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if intercept(w, r) {
			return
		}
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
}

// parents is the parents of commit in the fake's repository, in order.
func (rig *taskBranchRig) parents(t *testing.T, commit string) []string {
	t.Helper()
	line := fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "rev-list", "--parents", "-n", "1", commit)
	return strings.Fields(line)[1:]
}

// refs is every ref of the fake's repository and the commit it names, one line each.
func (rig *taskBranchRig) refs(t *testing.T) string {
	t.Helper()
	return fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "for-each-ref", "--format=%(refname) %(objectname)")
}

// A task that needs no task starts at the issue's default branch, whether it holds the issue's own
// branch or one of its own, and joins nothing.
func TestATaskWithNoNeedsStartsAtTheDefaultBranch(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	main := rig.github.Head(t, "main")
	for _, id := range []string{"a", "b"} {
		rig.run(t, id)
		branch := rig.branch(t, id)
		if head := rig.github.Head(t, branch); head != main {
			t.Errorf("task %s's branch %s stands at %q, want main's head %s", id, branch, head, main)
		}
		if conflicts := rig.task(t, id).JoinConflicts; len(conflicts) != 0 {
			t.Errorf("task %s's join conflicts = %v, want none", id, conflicts)
		}
	}
	if got, want := rig.branch(t, "b"), "legion/LEGION-208.b"; got != want {
		t.Fatalf("task b's branch = %s, want %s", got, want)
	}
}

// A task that needs one task starts at the head of that task's branch.
func TestATaskWithOneNeedStartsAtItsHead(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "d", needs: []string{"a"}})
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")

	rig.run(t, "d")

	if head := rig.github.Head(t, rig.branch(t, "d")); head != a {
		t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
	}
}

// twoNeeds is a plan whose task d needs tasks a and c, in that order.
var twoNeeds = []plannedTask{{id: "a"}, {id: "c"}, {id: "d", needs: []string{"a", "c"}}}

// A task that needs two tasks starts from their join: its branch starts at the first need's head,
// in the order of its needs, and the second need is merged into it, so the branch's head is a merge
// commit whose parents are the two needs' heads, in that order.
func TestATaskWithTwoNeedsStartsAtTheirMerge(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")

	rig.run(t, "d")

	head := rig.github.Head(t, rig.branch(t, "d"))
	if parents := rig.parents(t, head); !slices.Equal(parents, []string{a, c}) {
		t.Fatalf("the parents of task d's head %s = %v, want task a's head %s and task c's head %s", head, parents, a, c)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; len(conflicts) != 0 {
		t.Fatalf("task d's join conflicts = %v, want none", conflicts)
	}
}

// A need whose changes conflict with the needs joined before it is no refusal: GitHub's 409 is
// recorded as a join conflict of that need, and the branch stands on the needs that joined.
func TestAJoinThatConflictsIsRecordedAndTheBranchStandsOnTheFirstNeed(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c")

	rig.run(t, "d")

	if head := rig.github.Head(t, rig.branch(t, "d")); head != a {
		t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
		t.Fatalf("task d's join conflicts = %v, want [c]", conflicts)
	}
}

// A row that runs again, as an outbox row can, finds each need joined already: GitHub answers each
// merge with 204, and no ref of the repository moves.
func TestARowThatRunsAgainMovesNoRef(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.run(t, "d")
	before := rig.refs(t)

	rig.run(t, "d")

	if after := rig.refs(t); after != before {
		t.Fatalf("the refs after the row ran again:\n%s\nwant them as they were:\n%s", after, before)
	}
}

// GitHub's merge API takes no idempotency key, so a retry of a row whose merge GitHub made but
// whose answer was lost must not merge work pushed to the need since. GitHub merges task c's head
// into d's join branch and the answer is lost; then a commit is pushed to c's branch, and the same
// row runs again. The retry merges nothing new: d's branch stands at the first attempt's merge of
// a's and c's heads, and does not hold the pushed commit. The control: a new row, as a later start
// of the task queues, joins c's branch as it stands then.
func TestARetryAfterALostMergeAnswerMergesNoNewCommit(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	join := rig.branch(t, "d") + ".join"
	var mu sync.Mutex
	var pushed string
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/merges" && pushed == "" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the merge request: %v", err)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var merge struct {
				Base string `json:"base"`
				Head string `json:"head"`
			}
			if err := json.Unmarshal(body, &merge); err != nil {
				t.Errorf("decode the merge request: %v", err)
			}
			if merge.Base == join && (merge.Head == rig.branch(t, "c") || merge.Head == c) {
				made := httptest.NewRecorder()
				rig.github.Handler(made, r)
				if made.Code != http.StatusCreated {
					t.Errorf("GitHub's merge of c into the join = %d %s, want 201", made.Code, made.Body.String())
				}
				pushed = rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c2.txt": "c2\n"}, "c2")
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		}
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}
	if err := rig.execute(row); err == nil {
		t.Fatal("the attempt whose merge answer was lost = nil, want its failure, retried")
	}
	mu.Lock()
	c2 := pushed
	mu.Unlock()
	first := rig.github.Head(t, join)
	if c2 == "" || !slices.Equal(rig.parents(t, first), []string{a, c}) {
		t.Fatalf("the join's head after the lost answer has parents %v and c gained %q, want task a's head %s, task c's head %s and a push to c",
			rig.parents(t, first), c2, a, c)
	}

	if err := rig.execute(row); err != nil {
		t.Fatalf("the row's retry: %v", err)
	}

	if head := rig.github.Head(t, rig.branch(t, "d")); head != first {
		t.Fatalf("task d's branch stands at %s (parents %v) after the retry, want the first attempt's merge %s: the retry merged %s, pushed to c after GitHub merged c",
			head, rig.parents(t, head), first, c2)
	}

	rig.run(t, "d")
	rejoined := rig.github.Head(t, join)
	if parents := rig.parents(t, rejoined); !slices.Equal(parents, []string{first, c2}) {
		t.Fatalf("the join's head after a new row has parents %v, want the first join %s and c's new head %s", parents, first, c2)
	}
	if head := rig.github.Head(t, rig.branch(t, "d")); !slices.Equal(rig.parents(t, head), []string{first, rejoined}) {
		t.Fatalf("task d's branch after a new row has parents %v, want the first join %s and the new join %s", rig.parents(t, head), first, rejoined)
	}
}

// A row that did not finish and runs again after a newer row of its task ran joins the needs as
// they stand, never at the heads it kept before the newer row was queued, so it writes over the
// newer row's conflicts only what a join of the needs as they stand finds. Task d needs a and c.
// Row R1 reads a's and c's heads and fails at its first merge. A commit that conflicts with a's
// work is pushed to c. R2, which a later start of d queues, records c's conflict. Then R1 runs
// again, and d still records it. R2 is queued once R1 kept its heads, or between R1's read of the
// heads and its keeping of them.
func TestAnOlderRowRunAfterANewerRowJoinsTheNeedsAsTheyStand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// inRead queues R2 while GitHub answers R1's read of c's head, before R1 keeps the heads.
		inRead bool
	}{
		{name: "R2 queued after R1 kept its heads"},
		{name: "R2 queued between R1's read of the heads and its keeping of them", inRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
			rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			readC := "/repos/acme/widgets/git/ref/heads/" + rig.branch(t, "c")
			var mu sync.Mutex
			var queuedInRead int64
			failed := false
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				if tc.inRead && queuedInRead == 0 && r.Method == http.MethodGet && r.URL.Path == readC {
					var err error
					if queuedInRead, err = rig.queue("d"); err != nil {
						t.Errorf("queue R2 during R1's read of c's head: %v", err)
					}
				}
				if !failed && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/merges" {
					failed = true
					w.WriteHeader(http.StatusBadGateway)
					return true
				}
				return false
			})
			older, err := rig.queue("d")
			if err != nil {
				t.Fatalf("queue R1: %v", err)
			}
			if err := rig.execute(older); err == nil {
				t.Fatal("R1's first run = nil, want the failure of its first merge, retried")
			}
			rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c conflicts with a")
			mu.Lock()
			newer := queuedInRead
			mu.Unlock()
			if !tc.inRead {
				if newer, err = rig.queue("d"); err != nil {
					t.Fatalf("queue R2: %v", err)
				}
			} else if newer == 0 {
				t.Fatal("R2 was not queued during R1's read of c's head")
			}
			if err := rig.execute(newer); err != nil {
				t.Fatalf("R2's run: %v", err)
			}
			if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
				t.Fatalf("task d's join conflicts after R2 = %v, want [c]", conflicts)
			}

			if err := rig.execute(older); err != nil {
				t.Fatalf("R1's run again: %v", err)
			}

			if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
				t.Fatalf("task d's join conflicts after R1 ran again = %v, want [c]: R1 joined c at the head it read before R2 was queued", conflicts)
			}
		})
	}
}

// A row of a task whose branch GitHub has, where an earlier start left it before a later version
// gave the task another need, joins both needs on the separate join branch, then merges that
// branch into the task's branch, keeping the task's earlier head as the first parent.
func TestAStartAgainJoinsANeedItLacks(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, "d"), a)

	rig.run(t, "d")

	// A multi-need join now puts the needs' heads on .join, not directly on d.
	join := rig.github.Head(t, rig.branch(t, "d")+".join")
	if join == "" {
		t.Fatal("GitHub has no join branch for task d")
	}
	if parents := rig.parents(t, join); !slices.Equal(parents, []string{a, c}) {
		t.Fatalf("the parents of the join head %s = %v, want task a's head %s and task c's head %s", join, parents, a, c)
	}
	head := rig.github.Head(t, rig.branch(t, "d"))
	if parents := rig.parents(t, head); !slices.Equal(parents, []string{a, join}) {
		t.Fatalf("the parents of task d's head %s = %v, want its earlier head %s and its join branch's head %s", head, parents, a, join)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; len(conflicts) != 0 {
		t.Fatalf("task d's join conflicts = %v, want none", conflicts)
	}
}

// A row of a task the plan no longer holds, of an issue of a tree that lingers, or of a generation
// the issue has left finishes without acting: it makes no branch and moves no ref.
func TestATaskBranchRowThatServesNoStartingTaskFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	before := rig.refs(t)
	execute := func(task string, generation uint64) {
		t.Helper()
		row := mustOutboxRow(t, taskBranchIssue.Key, record.TaskBranch{Generation: generation, Task: task}, time.Now())
		if err := rig.runner.execute(context.Background(), row); err != nil {
			t.Fatalf("execute the branch row of task %s at generation %d: %v", task, generation, err)
		}
		if after := rig.refs(t); after != before {
			t.Fatalf("the refs after the row of task %s at generation %d:\n%s\nwant them as they were:\n%s", task, generation, after, before)
		}
	}

	execute("gone", taskBranchIssue.Generation)

	until := time.Now().Add(time.Hour)
	putOutboxIssue(t, rig.pool, rig.records, record.Issue{Key: "LEGION-210", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-210", Title: "Closed", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "V", LingerUntil: &until})
	child, root := taskBranchIssue, "LEGION-210"
	child.Tree, child.Parent = root, &root
	putOutboxIssue(t, rig.pool, rig.records, child)
	execute("b", taskBranchIssue.Generation)

	left := taskBranchIssue
	left.Generation++
	putOutboxIssue(t, rig.pool, rig.records, left)
	execute("b", taskBranchIssue.Generation)
}
