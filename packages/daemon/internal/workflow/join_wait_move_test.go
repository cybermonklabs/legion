package workflow

import (
	"context"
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

// Trigger (2). C reviews A and implements nothing; Z needs C, so C does not merge. A maintainer
// requests changes on C's pull request, which fails A (rejectedAttestation): A goes back to its
// implementation and C waits for its attestation. C's reviewer then reports, and A's implementer
// passes A again at its same head, so C's join of A stays current. The settle of A's pass joins C
// again at its first attesting step, its reviewer's (rejoinAttester): C runs there, waits for its
// join at the next attempt, and its task_branch row is queued. Before that join ends, a GitHub
// review decides C's round again:
//
//   - a request for changes: transition's TriggerReviewRejected (settleReview), which only
//     rejectedAttestation stands in front of;
//   - an approval: TriggerReviewApproved, which approveAttestation holds while any wait stands.
//
// Each must leave C waiting for its join with its row still acting, and start nothing after C.
// Every step goes through the engine; nothing is seeded past newAttestationFixture.
func TestJoinWaitMoveAGitHubReviewOfATaskRejoinedAtItsReviewer(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"changes_requested", "approved"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
			apply := applyFactsRaw(t, f.pool, f.engine)
			pr := f.pulls["c"]
			review := func(id int64, state, body string) intake.PullRequestReview {
				return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
					State: state, CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: body}
			}
			mustTake(t, "the first request for changes", apply("review-1", review(1, "changes_requested", "A fails.")))
			if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("setup: after the first request for changes A = %+v, C = %+v; want A back at its implementation and C waiting for its attestation", tasks["a"], tasks["c"])
			}
			mustTake(t, "C's reviewer's report", f.complete("c", claim.RoleReviewer, "rev-c", "", "c-review"))
			deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
			again := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
			again.Commit, again.HandoffRecord = "head-a", "a-again"
			again.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "A's implementation again at head-a", apply("a-again", again))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			before := tasks["c"]
			reviewers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c"))
			t.Logf("before the review: issue in %s; A = state %s, passed head %q; C = state %s, place %+v, wait %q, join attempt %d, joined head %q, joined inputs %v; C's task_branch rows' attempts %v; C's reviewer starts %d",
				issueAt(t, f.pool, f.issue.Key), tasks["a"].State, tasks["a"].PassedHead, before.State, before.Place, before.StepWait, before.JoinAttempt,
				before.JoinedHead, before.JoinedInputs, joinRowAttempts(t, f.pool, f.issue.Key, "c"), reviewers)
			if before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin || before.Counts.Pass != 1 {
				t.Fatalf("setup: C after A passed again = state %s, place %+v, wait %q, pass %d; want it joined again at its reviewer, waiting for its join",
					before.State, before.Place, before.StepWait, before.Counts.Pass)
			}
			if issueAt(t, f.pool, f.issue.Key) != phase.Reviewing {
				t.Fatalf("setup: the issue stands in %s, want reviewing, where C stands", issueAt(t, f.pool, f.issue.Key))
			}
			result, err := joinWaitFactAnswered(t, f.pool, f.engine, "review-2", review(2, state, "Again."))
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
				reviewerRow := func() record.PhaseRow {
					t.Helper()
					var found record.PhaseRow
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						rows, err := record.NewStore().Phases(t.Context(), tx, f.issue.Key)
						for _, row := range rows {
							if row.Role == claim.RoleReviewer && row.StepTask == "c" {
								found = row
							}
						}
						return err
					})
					return found
				}
				decision := func(row record.PhaseRow) string {
					if row.Decision == nil {
						return "none"
					}
					return row.Decision.State + " at " + row.Decision.Head
				}
				held := reviewerRow()
				t.Logf("C's reviewer's row after the held review: decision %s, completed %t", decision(held), held.Completed())
				joinEnds(t, f.pool, f.engine, f.issue.Key, "c")
				joined := tasksOf(t, f.pool, f.engine, f.issue.Key)
				row := reviewerRow()
				t.Logf("after C's join: issue in %s; C = state %s, place %+v, wait %q, joined head %q; C's reviewer starts %d; its row: decision %s, completed %t; A = state %s; Z = state %s",
					issueAt(t, f.pool, f.issue.Key), joined["c"].State, joined["c"].Place, joined["c"].StepWait, joined["c"].JoinedHead,
					len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")), decision(row), row.Completed(), joined["a"].State, joined["z"].State)
				if joined["c"].State != record.TaskRunning || joined["c"].StepWait != record.StepWaitNone {
					return
				}
				deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
				reported := f.complete("c", claim.RoleReviewer, "rev-c", "", "c-review-again")
				final := tasksOf(t, f.pool, f.engine, f.issue.Key)
				row = reviewerRow()
				t.Logf("after C's reviewer reported again: result %+v (refusal %+v); issue in %s; C = state %s, place %+v, wait %q, pass %d, passed head %q; its row: decision %s; A = state %s, pass %d; Z = state %s",
					reported, reported.Refusal, issueAt(t, f.pool, f.issue.Key), final["c"].State, final["c"].Place, final["c"].StepWait, final["c"].Counts.Pass,
					final["c"].PassedHead, decision(row), final["a"].State, final["a"].Counts.Pass, final["z"].State)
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
