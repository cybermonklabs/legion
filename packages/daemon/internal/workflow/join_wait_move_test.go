package workflow

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532's candidate (ProgressProof's FactNext, JoinWaitMove.md): the engine's transition can
// move a task out of its wait for its join (record.StepWaitJoin), since moveTask clears every wait
// (workflow/line.go's moveTask) and transition's one wait guard is the attestation wait. The join's
// task_branch row then finds no wait and finishes without acting (daemon/outbox_task_branch.go:
// `task.State != record.TaskRunning || task.StepWait != record.StepWaitJoin || task.JoinAttempt !=
// payload.Attempt`), so the task's branch never takes its needs' work. Each test below drives one
// trigger the write-up names and holds the task to what a join wait owes it: the trigger leaves it
// at its place waiting for its join, the queued row still acts, and no later step starts first.

// joinRowAttempts is the attempt of each queued task_branch row of key that joins task (a read of
// attestations is no join), oldest first.
func joinRowAttempts(t *testing.T, pool *pgxpool.Pool, key, task string) []int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(payload->>'attempt', '0') from outbox
		where kind = 'task_branch' and issue = $1 and payload->>'task' = $2
		and coalesce((payload->>'readAttestations')::boolean, false) = false order by id`, key, task)
	if err != nil {
		t.Fatalf("read the task_branch rows of task %s of %s: %v", task, key, err)
	}
	words, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the task_branch rows of task %s of %s: %v", task, key, err)
	}
	attempts := make([]int, len(words))
	for i, word := range words {
		if attempts[i], err = strconv.Atoi(word); err != nil {
			t.Fatalf("the attempt %q of a task_branch row of task %s of %s: %v", word, task, key, err)
		}
	}
	return attempts
}

// joinRowActs is whether the task_branch row of attempt acts for task as the store holds it: the
// outbox's executor finishes a row without acting unless its task runs, waits for its join, and
// stands at the row's attempt (daemon/outbox_task_branch.go, taskBranch).
func joinRowActs(task record.PlanTask, attempt int) bool {
	return task.State == record.TaskRunning && task.StepWait == record.StepWaitJoin && task.JoinAttempt == attempt
}

// joinWaitHeld fails the test unless task id of key still waits for its join at place, at the
// attempt before, and the last task_branch row queued for it would act.
func joinWaitHeld(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string, place record.TaskPlace, before record.PlanTask, what string) {
	t.Helper()
	after := tasksOf(t, pool, engine, key)[id]
	attempts := joinRowAttempts(t, pool, key, id)
	last := 0
	if len(attempts) > 0 {
		last = attempts[len(attempts)-1]
	}
	t.Logf("%s: issue in %s; %s = state %s, place %+v, wait %q, join attempt %d, joined head %q, joined inputs %v, passed head %q; its task_branch rows' attempts %v (the last acts: %t)",
		what, issueAt(t, pool, key), id, after.State, after.Place, after.StepWait, after.JoinAttempt, after.JoinedHead, after.JoinedInputs,
		after.PassedHead, attempts, joinRowActs(after, last))
	if after.State != record.TaskRunning || after.Place != place || after.StepWait != record.StepWaitJoin || after.JoinAttempt != before.JoinAttempt {
		t.Errorf("%s: %s = state %s, place %+v, wait %q, attempt %d; want it running at %+v, still waiting for its join at attempt %d",
			what, id, after.State, after.Place, after.StepWait, after.JoinAttempt, place, before.JoinAttempt)
	}
	if len(attempts) == 0 || !joinRowActs(after, last) {
		t.Errorf("%s: the task_branch rows of %s have attempts %v, and the last acts: %t; want the queued join of attempt %d to act",
			what, id, attempts, len(attempts) > 0 && joinRowActs(after, last), before.JoinAttempt)
	}
}

// Trigger (1). X needs A, and X's one step is the owner's acceptance, which plan validation takes
// for a task with needs and no implementation step (plan/validate_steps.go). A's pass starts X
// (startReady): moveTask puts X at its acceptance, running, waiting for its join, and the start
// queues X's task_branch row (line.go's moveTask, WaitForJoin). Before the join ends, the owner
// signs X off. The sign-off must leave X waiting for its join with its row still acting.
//
// On a plan that does not attest, A is seeded done and X waiting, and startReady is called as A's
// pass calls it (TestEachStartOfATaskWaitsForItsJoin's setup). On a plan that attests, A's
// implementer completes through the engine, as signoff_implements_nothing_test.go does; the
// fixture's joined head of the waiting X (newAttestationFixture writes one for every task) is
// cleared first, since no path writes a joined head before a task's first join.
func TestJoinWaitMoveTheOwnersSignOffBeforeTheJoinOfAnAcceptanceFirstTask(t *testing.T) {
	t.Parallel()
	for _, attests := range []bool{false, true} {
		name := "a plan that does not attest"
		if attests {
			name = "a plan that attests"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var pool *pgxpool.Pool
			var engine *Engine
			var key string
			if attests {
				f := newAttestationFixture(t,
					planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
					planTask{id: "x", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, needs: []string{"a"}, state: record.TaskWaiting})
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "x", "", nil)
				})
				mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
				pool, engine, key = f.pool, f.engine, f.issue.Key
			} else {
				pool, engine = migratedPool(t), returnEngine()
				root := stepRoot(t, pool, phase.Implementing)
				key = root.Key
				seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
				seedTasks(t, pool, key, root.Generation,
					planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
					planTask{id: "x", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, needs: []string{"a"}, state: record.TaskWaiting})
				seedTaskBranch(t, pool, key, "a", "legion/"+key)
				onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
					stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
					if err != nil {
						return err
					}
					return engine.startReady(ctx, tx, issue, stored, "", "")
				})
			}
			before := tasksOf(t, pool, engine, key)["x"]
			t.Logf("before the sign-off: issue in %s; X = state %s, place %+v, wait %q, join attempt %d, joined head %q; X's task_branch rows' attempts %v",
				issueAt(t, pool, key), before.State, before.Place, before.StepWait, before.JoinAttempt, before.JoinedHead, joinRowAttempts(t, pool, key, "x"))
			if before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin || before.JoinedHead != "" {
				t.Fatalf("setup: X before the sign-off = state %s, place %+v, wait %q, joined head %q; want it running at its acceptance, waiting for its first join",
					before.State, before.Place, before.StepWait, before.JoinedHead)
			}
			if issueAt(t, pool, key) != phase.Accepting {
				t.Fatalf("setup: the issue stands in %s, want accepting, where X stands", issueAt(t, pool, key))
			}
			by, generation, entry := treeArchitectsRead(t, pool, engine, key)
			result, err := joinWaitFactAnswered(t, pool, engine, "sign-off-x", intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "x"})
			t.Logf("the sign-off: error %v; refusal %+v; unspent %t", err, result.Refusal, result.Unspent)
			joinWaitHeld(t, pool, engine, key, "x", stepPlace(1), before, "after the owner's sign-off before X's join")
			if starts := taskStarts(t, pool, key, "x"); len(starts) != 0 {
				t.Errorf("X's starts after the sign-off = %+v, want none before its join", starts)
			}
			// What follows once the join ends: X's acceptance starts, and the owner signs off again.
			// Logged, not asserted: it is what a guard on the join wait leaves the owner.
			joinEnds(t, pool, engine, key, "x")
			joined := tasksOf(t, pool, engine, key)["x"]
			t.Logf("after X's join: issue in %s; X = state %s, place %+v, wait %q, joined head %q; X's starts %d",
				issueAt(t, pool, key), joined.State, joined.Place, joined.StepWait, joined.JoinedHead, len(taskStarts(t, pool, key, "x")))
			by, generation, entry = treeArchitectsRead(t, pool, engine, key)
			result, err = joinWaitFactAnswered(t, pool, engine, "sign-off-x-again", intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "x"})
			final := tasksOf(t, pool, engine, key)["x"]
			t.Logf("the sign-off after X's join: error %v; refusal %+v; issue in %s; X = state %s, place %+v, wait %q, passed head %q",
				err, result.Refusal, issueAt(t, pool, key), final.State, final.Place, final.StepWait, final.PassedHead)
		})
	}
}

// reviewerRowOf is the reviewer's phases row of task of key, the zero row where it has none.
func reviewerRowOf(t *testing.T, pool *pgxpool.Pool, key, task string) record.PhaseRow {
	t.Helper()
	var found record.PhaseRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(t.Context(), tx, key)
		for _, row := range rows {
			if row.Role == claim.RoleReviewer && row.StepTask == task {
				found = row
			}
		}
		return err
	})
	return found
}

// joinWaitDecision names the review decision row holds, "none" where it holds none.
func joinWaitDecision(row record.PhaseRow) string {
	if row.Decision == nil {
		return "none"
	}
	return fmt.Sprintf("%s at %s (person %t)", row.Decision.State, row.Decision.Head, row.Decision.Person)
}

// rejoinedReviewer is a task C that the settle joined again at its reviewer, waiting for that join
// (rejoinedAtItsReviewer): its fixture, the apply of its facts, and C as the rejoin left it.
type rejoinedReviewer struct {
	f      *attestationFixture
	apply  func(id string, fact intake.Fact) intake.Result
	before record.PlanTask
}

// review is a maintainer's review of C's pull request at head, of state, with GitHub's review id.
func (r rejoinedReviewer) review(id int64, head, state, body string) intake.PullRequestReview {
	pr := r.f.pulls["c"]
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
		State: state, CommitID: head, HeadSHA: head, Author: "maintainer", AuthorCanWrite: true, Body: body}
}

// rejoinedAtItsReviewer: C reviews A and implements nothing; Z needs C, so C does not merge. C's pull
// request stands at head (head-c, or a head spelled as GitHub spells one where a test needs the
// reviewer's own review, whose head main reads from its Legion footer). A maintainer requests
// changes on C's pull request, which fails A (rejectedAttestation): A goes back to its
// implementation and C waits for its attestation. C's reviewer then reports at head, and A's
// implementer passes A again at again, pushed to A's pull request first where it is a new head. The
// settle of A's pass joins C again at its first attesting step, its reviewer's (rejoinAttester): C
// runs there, waits for its join at the next attempt, and its task_branch row is queued. Every step
// goes through the engine; nothing is seeded past newAttestationFixture, whose pull request and
// joined head of C are put at head where it is not head-c.
func rejoinedAtItsReviewer(t *testing.T, again, head string) rejoinedReviewer {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
	if head != "head-c" {
		pullC := f.pulls["c"]
		pullC.HeadSHA = head
		seedPR(t, f.pool, pullC)
		f.pulls["c"] = pullC
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			stored, err := records.Plan(t.Context(), tx, f.issue.Key, 1)
			if err != nil {
				return err
			}
			inputs, _ := stored.JoinInputs("c")
			return records.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "c", head, inputs)
		})
	}
	r := rejoinedReviewer{f: f, apply: applyFactsRaw(t, f.pool, f.engine)}
	mustTake(t, "the first request for changes", r.apply("review-1", r.review(1, head, "changes_requested", "A fails.")))
	if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("setup: after the first request for changes A = %+v, C = %+v; want A back at its implementation and C waiting for its attestation", tasks["a"], tasks["c"])
	}
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "")
	report.Commit, report.HandoffRecord = head, "c-review"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
	mustTake(t, "C's reviewer's report", r.apply("c-review", report))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	if again != "head-a" {
		pullA := f.pulls["a"]
		mustTake(t, "A's push of "+again, r.apply("a-push", intake.PullRequestSynchronized{
			Repo: pullA.Repo, Number: pullA.Number, Branch: pullA.Branch, Before: pullA.HeadSHA, HeadSHA: again}))
	}
	done := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	done.Commit, done.HandoffRecord = again, "a-again"
	done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation again at "+again, r.apply("a-again", done))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	r.before = tasks["c"]
	row := reviewerRowOf(t, f.pool, f.issue.Key, "c")
	t.Logf("C joined again: issue in %s; A = state %s, passed head %q; C = state %s, place %+v, wait %q, join attempt %d, joined head %q, joined inputs %v; C's task_branch rows' attempts %v; C's reviewer starts %d; C's reviewer's row: commit %q, completed %t, decision %s",
		issueAt(t, f.pool, f.issue.Key), tasks["a"].State, tasks["a"].PassedHead, r.before.State, r.before.Place, r.before.StepWait, r.before.JoinAttempt,
		r.before.JoinedHead, r.before.JoinedInputs, joinRowAttempts(t, f.pool, f.issue.Key, "c"), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")),
		row.HandoffCommit, row.Completed(), joinWaitDecision(row))
	if tasks["a"].PassedHead != again || r.before.State != record.TaskRunning || r.before.Place != stepPlace(1) || r.before.StepWait != record.StepWaitJoin || r.before.Counts.Pass != 1 {
		t.Fatalf("setup: after A passed again at %s, A's passed head %q, C = state %s, place %+v, wait %q, pass %d; want C joined again at its reviewer, waiting for its join",
			again, tasks["a"].PassedHead, r.before.State, r.before.Place, r.before.StepWait, r.before.Counts.Pass)
	}
	if issueAt(t, f.pool, f.issue.Key) != phase.Reviewing {
		t.Fatalf("setup: the issue stands in %s, want reviewing, where C stands", issueAt(t, f.pool, f.issue.Key))
	}
	return r
}

// Trigger (2). C, joined again at its reviewer (rejoinedAtItsReviewer, A passing again at its same
// head, so C's join of A stays current), waits for that join. Before the join ends, a GitHub review
// decides C's round again:
//
//   - a request for changes: transition's TriggerReviewRejected (settleReview), which only
//     rejectedAttestation stands in front of;
//   - an approval: TriggerReviewApproved, which approveAttestation holds while any wait stands.
//
// Each must leave C waiting for its join with its row still acting, and start nothing after C.
func TestJoinWaitMoveAGitHubReviewOfATaskRejoinedAtItsReviewer(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"changes_requested", "approved"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-c")
			f, apply, before := r.f, r.apply, r.before
			reviewers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c"))
			result, err := joinWaitFactAnswered(t, f.pool, f.engine, "review-2", r.review(2, "head-c", state, "Again."))
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)
			t.Logf("the review %s: error %v; refusal %+v; A = state %s, place %+v, pass %d; Z = state %s; C's reviewer starts %d; Z's starts %d",
				state, err, result.Refusal, after["a"].State, after["a"].Place, after["a"].Counts.Pass, after["z"].State,
				len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")), len(taskStarts(t, f.pool, f.issue.Key, "z")))
			joinWaitHeld(t, f.pool, f.engine, f.issue.Key, "c", stepPlace(1), before, "after the review "+state+" before C's join")
			if got := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")); got != reviewers {
				t.Errorf("C's reviewer starts went from %d to %d before its join", reviewers, got)
			}
			if z := after["z"]; z.State != record.TaskWaiting {
				t.Errorf("Z, which needs C, after the review = %+v; want it waiting: C never passed", z)
			}
			if after["a"].State != record.TaskRunning {
				// The review was held: C's join ends, C's reviewer starts, and it reports again.
				// Logged, not asserted: whether the review's decision stays on C's reviewer's row and
				// decides the round once the reviewer reports, or is lost.
				held := reviewerRowOf(t, f.pool, f.issue.Key, "c")
				t.Logf("C's reviewer's row after the held review: decision %s, completed %t", joinWaitDecision(held), held.Completed())
				joinEnds(t, f.pool, f.engine, f.issue.Key, "c")
				joined := tasksOf(t, f.pool, f.engine, f.issue.Key)
				row := reviewerRowOf(t, f.pool, f.issue.Key, "c")
				t.Logf("after C's join: issue in %s; C = state %s, place %+v, wait %q, joined head %q; C's reviewer starts %d; its row: decision %s, completed %t; A = state %s; Z = state %s",
					issueAt(t, f.pool, f.issue.Key), joined["c"].State, joined["c"].Place, joined["c"].StepWait, joined["c"].JoinedHead,
					len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")), joinWaitDecision(row), row.Completed(), joined["a"].State, joined["z"].State)
				if joined["c"].State != record.TaskRunning || joined["c"].StepWait != record.StepWaitNone {
					return
				}
				deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
				reported := f.complete("c", claim.RoleReviewer, "rev-c", "", "c-review-again")
				final := tasksOf(t, f.pool, f.engine, f.issue.Key)
				row = reviewerRowOf(t, f.pool, f.issue.Key, "c")
				t.Logf("after C's reviewer reported again: result %+v (refusal %+v); issue in %s; C = state %s, place %+v, wait %q, pass %d, passed head %q; its row: decision %s; A = state %s, pass %d; Z = state %s",
					reported, reported.Refusal, issueAt(t, f.pool, f.issue.Key), final["c"].State, final["c"].Place, final["c"].StepWait, final["c"].Counts.Pass,
					final["c"].PassedHead, joinWaitDecision(row), final["a"].State, final["a"].Counts.Pass, final["z"].State)
				return
			}
			// What follows: where the review sent A back, A's implementer passes it again at head-a,
			// and the settle of that pass must join C again, at a new attempt whose row acts, before
			// anything after C starts.
			deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
			third := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
			third.Commit, third.HandoffRecord = "head-a", "a-third"
			third.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))
			later := tasksOf(t, f.pool, f.engine, f.issue.Key)
			attempts := joinRowAttempts(t, f.pool, f.issue.Key, "c")
			last := attempts[len(attempts)-1]
			t.Logf("after A passed again: A = state %s, passed head %q; C = state %s, place %+v, wait %q, join attempt %d, pass %d; C's task_branch rows' attempts %v (the last acts: %t); Z = state %s; Z's starts %d",
				later["a"].State, later["a"].PassedHead, later["c"].State, later["c"].Place, later["c"].StepWait, later["c"].JoinAttempt, later["c"].Counts.Pass,
				attempts, joinRowActs(later["c"], last), later["z"].State, len(taskStarts(t, f.pool, f.issue.Key, "z")))
			if c := later["c"]; c.StepWait != record.StepWaitJoin || c.JoinAttempt <= before.JoinAttempt || !joinRowActs(c, last) {
				t.Errorf("C after A passed again = wait %q, attempt %d; want it joined again at an attempt after %d, its row acting", c.StepWait, c.JoinAttempt, before.JoinAttempt)
			}
			if z := later["z"]; z.State != record.TaskWaiting {
				t.Errorf("Z after A passed again = %+v; want it waiting", z)
			}
		})
	}
}

// A person's approval at a reviewer-first task's first start, on a plan that does not attest. A
// is done on the issue's branch; C reviews and needs A; Z needs C. startReady starts C as A's pass
// does: C runs at its reviewer, waits for its first join, and its task_branch row is queued. A
// maintainer approves C's pull request before that join ends. The approval must leave C waiting
// for its join with its row acting, and start nothing after C.
//
// C's pull request is seeded (seedTaskPRs, #44 on C's branch at head-c), which no path writes
// before C's first join: that join makes C's branch (daemon/outbox_task_branch.go's joinBranchAt)
// and opens the pull request of a task that implements nothing (openTaskPullRequest). So the test
// asks what the approval would do if a pull request stood there. The control seeds C's reviewer's
// row as completed at head-c, which no path writes at a first start either: a person's approval
// waits for the reviewer's completion (review.go's pullRound), so with that row the approval is no
// longer held there, and the test shows whether anything else holds it.
func TestJoinWaitMoveAPersonsApprovalAtAReviewerFirstTasksFirstJoin(t *testing.T) {
	t.Parallel()
	for _, completed := range []bool{false, true} {
		name := "C's reviewer has not run"
		if completed {
			name = "control: C's reviewer's row seeded completed at head-c"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			key := root.Key
			seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
			seedTasks(t, pool, key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskWaiting},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
			seedTaskBranch(t, pool, key, "a", "legion/"+key)
			onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
				if err != nil {
					return err
				}
				return engine.startReady(ctx, tx, issue, stored, "", "")
			})
			before := tasksOf(t, pool, engine, key)["c"]
			if before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin {
				t.Fatalf("setup: C after startReady = state %s, place %+v, wait %q; want it running at its reviewer, waiting for its first join",
					before.State, before.Place, before.StepWait)
			}
			if issueAt(t, pool, key) != phase.Reviewing {
				t.Fatalf("setup: the issue stands in %s, want reviewing, where C stands", issueAt(t, pool, key))
			}
			seedTaskPRs(t, pool, key, "c")
			pr := pullRequestsOf(t, pool, key)[44]
			if completed {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutPhase(t.Context(), tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1,
						HandoffCommit: pr.HeadSHA, HandoffRecord: "seeded", HandoffVersion: 1, CompletedAt: stepClock})
				})
			}
			t.Logf("before the approval: issue in %s; C = state %s, place %+v, wait %q, join attempt %d, joined head %q, branch %q; C's pull request #%d on %s at %s; C's task_branch rows' attempts %v",
				issueAt(t, pool, key), before.State, before.Place, before.StepWait, before.JoinAttempt, before.JoinedHead, before.BranchOf(key),
				pr.Number, pr.Branch, pr.HeadSHA, joinRowAttempts(t, pool, key, "c"))
			approval := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 1, SubmittedAt: stepClock.Add(time.Minute), State: "approved",
				CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "Looks good."}
			result, err := joinWaitFactAnswered(t, pool, engine, "approval", approval)
			after := tasksOf(t, pool, engine, key)
			row := reviewerRowOf(t, pool, key, "c")
			t.Logf("the approval: error %v; refusal %+v; C = state %s, place %+v, wait %q, passed head %q, joined head %q; C's reviewer's row: completed %t, decision %s; Z = state %s; Z's starts %d",
				err, result.Refusal, after["c"].State, after["c"].Place, after["c"].StepWait, after["c"].PassedHead, after["c"].JoinedHead,
				row.Completed(), joinWaitDecision(row), after["z"].State, len(taskStarts(t, pool, key, "z")))
			joinWaitHeld(t, pool, engine, key, "c", stepPlace(1), before, "after a person's approval before C's first join")
			if z := after["z"]; z.State != record.TaskWaiting {
				t.Errorf("Z, which needs C, after the approval = state %s; want it waiting: C never passed", z.State)
			}
		})
	}
}

// A person's approval after the rejoined reviewer's join ends. C is joined again at its reviewer
// (rejoinedAtItsReviewer), and its join ends: C's reviewer starts again, told to read the corrected
// joined inputs, and has not reported on this join. A maintainer approves C's pull request at the
// head the join left. A person's approval waits for the reviewer's completion (review.go's
// pullRound), and the rejoin's start of the reviewer is a new round: the approval must not decide
// it on the report C's reviewer gave before the rejoin. C stays running at its reviewer and Z
// waits. Then C's reviewer reports on the new join, and the approval decides: C passes.
//
// Two lines: A passes again at its same head, so the join leaves C's head at head-c, the head of
// the reviewer's earlier report; or A passes again at head-a2 and the join's merge moves C's pull
// request to head-c2 (its synchronize applied as the webhook of the join's push brings it, then
// GitHub's mergeability answer for head-c2, as the daemon's read of the new head brings it).
func TestJoinWaitMoveAPersonsApprovalAfterTheRejoinedReviewersJoin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, again, joined string
	}{
		{name: "the join leaves C's head as it was", again: "head-a", joined: "head-c"},
		{name: "the join moves C's head", again: "head-a2", joined: "head-c2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, tc.again, "head-c")
			f, key := r.f, r.f.issue.Key
			if tc.joined != "head-c" {
				pullC := f.pulls["c"]
				mustTake(t, "the push of C's join to its branch", r.apply("c-join-push", intake.PullRequestSynchronized{
					Repo: pullC.Repo, Number: pullC.Number, Branch: pullC.Branch, Before: pullC.HeadSHA, HeadSHA: tc.joined}))
				read := r.apply("c-mergeability", intake.PullRequestMergeability{Repo: pullC.Repo, Number: pullC.Number, HeadSHA: tc.joined,
					Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
				t.Logf("GitHub's mergeability answer for %s: %+v", tc.joined, read)
			}
			joinEnds(t, f.pool, f.engine, key, "c")
			joined := tasksOf(t, f.pool, f.engine, key)
			row := reviewerRowOf(t, f.pool, key, "c")
			t.Logf("after C's join: issue in %s; C = state %s, place %+v, wait %q, joined head %q, joined inputs %v; C's reviewer starts %d; C's reviewer's row: commit %q, record %q, completed %t, decision %s; Z = state %s",
				issueAt(t, f.pool, key), joined["c"].State, joined["c"].Place, joined["c"].StepWait, joined["c"].JoinedHead, joined["c"].JoinedInputs,
				len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c")), row.HandoffCommit, row.HandoffRecord, row.Completed(), joinWaitDecision(row), joined["z"].State)
			if c := joined["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || c.JoinedHead != tc.joined {
				t.Fatalf("setup: C after its join = state %s, place %+v, wait %q, joined head %q; want it running at its reviewer with no wait, joined at %s",
					c.State, c.Place, c.StepWait, c.JoinedHead, tc.joined)
			}
			mustTake(t, "a maintainer's approval at "+tc.joined, r.apply("approval", r.review(3, tc.joined, "approved", "Looks good.")))
			after := tasksOf(t, f.pool, f.engine, key)
			row = reviewerRowOf(t, f.pool, key, "c")
			t.Logf("after the approval: issue in %s; C = state %s, place %+v, wait %q, pass %d, passed head %q; C's reviewer's row: commit %q, completed %t, decision %s; Z = state %s; Z's starts %d",
				issueAt(t, f.pool, key), after["c"].State, after["c"].Place, after["c"].StepWait, after["c"].Counts.Pass, after["c"].PassedHead,
				row.HandoffCommit, row.Completed(), joinWaitDecision(row), after["z"].State, len(taskStarts(t, f.pool, key, "z")))
			if c := after["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone {
				t.Errorf("C after a person's approval, before its reviewer reported on the new join = state %s, place %+v, wait %q, passed head %q; want it still running at its reviewer: the approval waits for the reviewer's report on this join",
					c.State, c.Place, c.StepWait, c.PassedHead)
				return
			}
			if z := after["z"]; z.State != record.TaskWaiting {
				t.Errorf("Z, which needs C, after the approval = state %s; want it waiting", z.State)
			}
			// The control: once C's reviewer reports on the new join, at the head the join left, the
			// approval decides the round.
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
			done.Commit, done.HandoffRecord = tc.joined, "c-review-new-join"
			done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
			reported := r.apply("c-review-new-join", done)
			final := tasksOf(t, f.pool, f.engine, key)
			t.Logf("after C's reviewer reported on the new join: result %+v (refusal %+v); C = state %s, place %+v, wait %q, passed head %q; Z = state %s",
				reported, reported.Refusal, final["c"].State, final["c"].Place, final["c"].StepWait, final["c"].PassedHead, final["z"].State)
			if final["c"].State != record.TaskPassed || final["c"].PassedHead != tc.joined {
				t.Errorf("C after its reviewer's report on the new join = state %s, passed head %q; want it passed at %s on the approval",
					final["c"].State, final["c"].PassedHead, tc.joined)
			}
		})
	}
}

// Case (iii), ProgressProof's FJ.lean fj_moves: a first join, not a rejoin. On a plan that attests, A
// implements; X implements nothing, needs A, and its line is a review step, which attests, then the
// owner's acceptance. A passes at head-a (its implementer's completion through the engine), and
// startReady starts X: X runs at place 1, waits for its first join (attempt 1, joined head ""), and
// no run of X's reviewer exists yet. X's own pull request stands open at head-a. A fresh request for
// changes at head-a arrives before the join ends, from a maintainer, or from the review App with no
// record of the daemon submitting it, so not the reviewer's own. It must leave X waiting for its
// join with its row acting. Where it sends A back instead, A's implementer passes A again at head-a,
// and X must then be joined again at a join whose row acts, not left waiting for an attestation.
//
// Two writes are seeded, as the copy's state has them and no path writes them before X's first
// join: X's joined head is cleared (newAttestationFixture writes one for every task), and X's own
// pull request is put at head-a (that join makes X's branch and opens the pull request,
// daemon/outbox_task_branch.go's joinBranchAt and openTaskPullRequest).
func TestJoinWaitMoveARequestForChangesAtAnAttestersFirstJoin(t *testing.T) {
	t.Parallel()
	for _, app := range []bool{false, true} {
		name := "a maintainer's request for changes"
		if app {
			name = "the review App's request for changes, not the reviewer's own"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "x", steps: []string{"reviewer", "acceptance:owner"}, agents: []claim.Agent{"rev-x", "owner"}, needs: []string{"a"}, state: record.TaskWaiting})
			key := f.issue.Key
			apply := applyFactsRaw(t, f.pool, f.engine)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return record.NewStore().SetJoinedHeads(t.Context(), tx, key, 1, "x", "", nil)
			})
			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			a1 := tasksOf(t, f.pool, f.engine, key)["a"].PassedHead
			pullX := f.pulls["x"]
			pullX.HeadSHA = a1
			seedPR(t, f.pool, pullX)
			before := tasksOf(t, f.pool, f.engine, key)["x"]
			run := taskRoleRun(t, f.pool, f.engine, key, "x", claim.RoleReviewer)
			t.Logf("before the review: issue in %s; A's passed head %q; X = state %s, place %+v, wait %q, join attempt %d, joined head %q; X's reviewer's run entry %d; X's pull request #%d at %s; X's task_branch rows' attempts %v",
				issueAt(t, f.pool, key), a1, before.State, before.Place, before.StepWait, before.JoinAttempt, before.JoinedHead, run.Entry.Entry,
				pullX.Number, pullX.HeadSHA, joinRowAttempts(t, f.pool, key, "x"))
			if a1 == "" || before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin ||
				before.JoinAttempt != 1 || before.JoinedHead != "" || run.Entry.Entry != 0 {
				t.Fatalf("setup: X before the review = state %s, place %+v, wait %q, attempt %d, joined head %q, reviewer's entry %d; want it at its first join, no run of its reviewer",
					before.State, before.Place, before.StepWait, before.JoinAttempt, before.JoinedHead, run.Entry.Entry)
			}
			if issueAt(t, f.pool, key) != phase.Reviewing {
				t.Fatalf("setup: the issue stands in %s, want reviewing, where X stands", issueAt(t, f.pool, key))
			}
			review := intake.PullRequestReview{Repo: pullX.Repo, Number: pullX.Number, ID: 1, SubmittedAt: stepClock.Add(time.Hour),
				State: "changes_requested", CommitID: a1, HeadSHA: a1, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
			if app {
				review.Author, review.AuthorCanWrite = testReviewApp, false
			}
			result, err := joinWaitFactAnswered(t, f.pool, f.engine, "review-x", review)
			after := tasksOf(t, f.pool, f.engine, key)
			var evidence []record.Attestation
			seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
				evidence, err = record.NewStore().Attestations(t.Context(), tx, key, 1)
				return err
			})
			row := reviewerRowOf(t, f.pool, key, "x")
			t.Logf("the review: error %v; refusal %+v; A = state %s, pass %d; X's reviewer's row: completed %t, decision %s; evidence %+v",
				err, result.Refusal, after["a"].State, after["a"].Counts.Pass, row.Completed(), joinWaitDecision(row), evidence)
			joinWaitHeld(t, f.pool, f.engine, key, "x", stepPlace(1), before, "after the request for changes before X's first join")
			if after["a"].State != record.TaskRunning {
				return
			}
			// What follows: A was sent back. Its implementer passes it again at head-a, and the settle
			// of that pass must join X again at a join whose row acts.
			deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
			again := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
			again.Commit, again.HandoffRecord = a1, "a-again"
			again.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "A's implementation again at "+a1, apply("a-again", again))
			later := tasksOf(t, f.pool, f.engine, key)
			attempts := joinRowAttempts(t, f.pool, key, "x")
			last := attempts[len(attempts)-1]
			row = reviewerRowOf(t, f.pool, key, "x")
			t.Logf("after A passed again: A = state %s, passed head %q; X = state %s, place %+v, wait %q, join attempt %d, pass %d, joined head %q; X's task_branch rows' attempts %v (the last acts: %t); X's reviewer's row: completed %t, decision %s; X's starts %d",
				later["a"].State, later["a"].PassedHead, later["x"].State, later["x"].Place, later["x"].StepWait, later["x"].JoinAttempt, later["x"].Counts.Pass,
				later["x"].JoinedHead, attempts, joinRowActs(later["x"], last), row.Completed(), joinWaitDecision(row), len(taskStarts(t, f.pool, key, "x")))
			if x := later["x"]; x.StepWait != record.StepWaitJoin || !joinRowActs(x, last) {
				t.Errorf("X after A passed again = state %s, wait %q, attempt %d; want it joined again, its row acting: nothing else starts its reviewer",
					x.State, x.StepWait, x.JoinAttempt)
			}
		})
	}
}

// Case (iv): the rejoined reviewer's report after its join. C is joined again at its reviewer
// (rejoinedAtItsReviewer, A passing again at its same head, C's pull request at headOne), and its
// join ends: C's reviewer starts again, told to read the corrected joined inputs. The round before
// the rejoin ended on a maintainer's request for changes at headOne. C's reviewer then reports on
// the new join:
//
//   - its own approval at headOne (the review App's review the daemon submitted for the reviewer's
//     claim: joinWaitReviewersOwn), then its completion at headOne;
//   - its completion at headOne with no new decision.
//
// The round must be judged on the new report: the request for changes of the round before the
// rejoin must not reject it again and send A back a second time. The approval passes C at headOne;
// the plain completion decides nothing and leaves C running at its reviewer.
func TestJoinWaitMoveTheRejoinedReviewersReportAfterItsJoin(t *testing.T) {
	t.Parallel()
	for _, approves := range []bool{true, false} {
		name := "the reviewer's own approval, then its completion"
		if !approves {
			name = "the reviewer's completion with no new decision"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", headOne)
			f, key := r.f, r.f.issue.Key
			joinEnds(t, f.pool, f.engine, key, "c")
			joined := tasksOf(t, f.pool, f.engine, key)
			row := reviewerRowOf(t, f.pool, key, "c")
			t.Logf("after C's join: issue in %s; A = state %s, pass %d; C = state %s, place %+v, wait %q, joined head %q; C's reviewer's row: commit %q, record %q, completed %t, decision %s",
				issueAt(t, f.pool, key), joined["a"].State, joined["a"].Counts.Pass, joined["c"].State, joined["c"].Place, joined["c"].StepWait, joined["c"].JoinedHead,
				row.HandoffCommit, row.HandoffRecord, row.Completed(), joinWaitDecision(row))
			if c := joined["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || c.JoinedHead != headOne {
				t.Fatalf("setup: C after its join = state %s, place %+v, wait %q, joined head %q; want it running at its reviewer with no wait, joined at headOne",
					c.State, c.Place, c.StepWait, c.JoinedHead)
			}
			passes := joined["a"].Counts.Pass
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			if approves {
				own := r.apply("c-own-approval", joinWaitReviewersOwn(t, f.pool, f.engine, key, "c", f.pulls["c"], 2, "approved", headOne))
				mid := tasksOf(t, f.pool, f.engine, key)
				row = reviewerRowOf(t, f.pool, key, "c")
				t.Logf("after the reviewer's own approval: result %+v (refusal %+v); C = state %s, wait %q, passed head %q; A = state %s, pass %d; C's reviewer's row: completed %t, decision %s",
					own, own.Refusal, mid["c"].State, mid["c"].StepWait, mid["c"].PassedHead, mid["a"].State, mid["a"].Counts.Pass, row.Completed(), joinWaitDecision(row))
			}
			done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
			done.Commit, done.HandoffRecord = headOne, "c-review-new-join"
			done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
			reported := r.apply("c-review-new-join", done)
			final := tasksOf(t, f.pool, f.engine, key)
			row = reviewerRowOf(t, f.pool, key, "c")
			t.Logf("after C's reviewer reported on the new join: result %+v (refusal %+v); issue in %s; C = state %s, place %+v, wait %q, passed head %q; A = state %s, pass %d; C's reviewer's row: commit %q, completed %t, decision %s; Z = state %s",
				reported, reported.Refusal, issueAt(t, f.pool, key), final["c"].State, final["c"].Place, final["c"].StepWait, final["c"].PassedHead,
				final["a"].State, final["a"].Counts.Pass, row.HandoffCommit, row.Completed(), joinWaitDecision(row), final["z"].State)
			if a := final["a"]; a.State != record.TaskPassed || a.Counts.Pass != passes {
				t.Errorf("A after C's reviewer reported on the new join = state %s, pass %d (was %d); want it passed, not sent back: the request for changes of the round before the rejoin rejected the new round",
					a.State, a.Counts.Pass, passes)
			}
			if approves {
				if c := final["c"]; c.State != record.TaskPassed || c.PassedHead != headOne {
					t.Errorf("C after its reviewer's own approval and report = state %s, wait %q, passed head %q; want it passed at headOne", c.State, c.StepWait, c.PassedHead)
				}
				return
			}
			if c := final["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone {
				t.Errorf("C after its reviewer's completion with no new decision = state %s, place %+v, wait %q; want it running at its reviewer, the round undecided",
					c.State, c.Place, c.StepWait)
			}
		})
	}
}
