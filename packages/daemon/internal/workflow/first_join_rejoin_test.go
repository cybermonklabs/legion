package workflow

import (
	"fmt"
	"slices"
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

// INFRA-6532, ClassifyJoinWait's case (iii) (ProgressProof's FJ.lean fj_moves), as LEGION ruled at
// 2026-12-19 11:30:16Z (option (a)). A maintainer requests changes at an attester's first join: the
// attester X implements nothing and waits for its first join, so it has no run yet and no joined head.
// The request takes the attesting path. rejectedAttestation writes A's fail evidence at entry 0 (the
// zero Run entryRunOn answers), A goes back to its implementation, and waitAttestation writes X's
// attestation wait over its join wait. The ruling keeps that. Once A passes again, the settle must
// join X again, since X has no report of its own that could ever stand: its reviewer's start was the
// one held behind the join. Before the ruling the settle skipped X at the reviewer's guard (its row is
// not completed, and a person's request for changes is no approval), so X stalled for good.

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

// reviewDecision names the review decision row holds, "none" where it holds none.
func reviewDecision(row record.PhaseRow) string {
	if row.Decision == nil {
		return "none"
	}
	return fmt.Sprintf("%s at %s (person %t)", row.Decision.State, row.Decision.Head, row.Decision.Person)
}

// firstJoin is an attesting plan of two tasks. A implements. X implements nothing, needs A, and its
// line is a review step, which attests, then the owner's acceptance. A's implementer completes
// through the engine, so A passes at its head, and startReady starts X: X runs at place 1 and waits
// for its first join at attempt 1, with no run of its reviewer. X's own pull request stands open at
// A's head.
//
// Two writes are seeded, as the copy's state has them, since no path makes them before X's first join:
// X's joined head is set to joined (newAttestationFixture writes "head-x" for every task, and no path
// writes one before a first join, so the case sets ""), and X's pull request is put at A's head (that
// join makes X's branch and opens the pull request, daemon/outbox_task_branch.go's joinBranchAt and
// openTaskPullRequest).
type firstJoin struct {
	f      *attestationFixture
	key    string
	apply  func(id string, fact intake.Fact) intake.Result
	a1     string
	pullX  record.PullRequest
	before record.PlanTask
}

func newFirstJoin(t *testing.T, joined string) firstJoin {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"reviewer", "acceptance:owner"}, agents: []claim.Agent{"rev-x", "owner"}, needs: []string{"a"}, state: record.TaskWaiting})
	j := firstJoin{f: f, key: f.issue.Key, apply: applyFactsRaw(t, f.pool, f.engine)}
	if joined != "head-x" {
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			return record.NewStore().SetJoinedHeads(t.Context(), tx, j.key, 1, "x", joined, nil)
		})
	}
	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	j.a1 = tasksOf(t, f.pool, f.engine, j.key)["a"].PassedHead
	j.pullX = f.pulls["x"]
	j.pullX.HeadSHA = j.a1
	seedPR(t, f.pool, j.pullX)
	j.before = tasksOf(t, f.pool, f.engine, j.key)["x"]
	run := taskRoleRun(t, f.pool, f.engine, j.key, "x", claim.RoleReviewer)
	t.Logf("before the review: issue in %s; A's passed head %q; X = state %s, place %+v, wait %q, join attempt %d, joined head %q; X's reviewer's run entry %d; X's pull request #%d at %s; X's task_branch rows' attempts %v",
		issueAt(t, f.pool, j.key), j.a1, j.before.State, j.before.Place, j.before.StepWait, j.before.JoinAttempt, j.before.JoinedHead, run.Entry.Entry,
		j.pullX.Number, j.pullX.HeadSHA, joinRowAttempts(t, f.pool, j.key, "x"))
	if j.a1 == "" || j.before.State != record.TaskRunning || j.before.Place != stepPlace(1) || j.before.StepWait != record.StepWaitJoin ||
		j.before.JoinAttempt != 1 || j.before.JoinedHead != joined || run.Entry.Entry != 0 {
		t.Fatalf("setup: X before the review = state %s, place %+v, wait %q, attempt %d, joined head %q, reviewer's entry %d; want it at its first join with joined head %q, no run of its reviewer",
			j.before.State, j.before.Place, j.before.StepWait, j.before.JoinAttempt, j.before.JoinedHead, run.Entry.Entry, joined)
	}
	if issueAt(t, f.pool, j.key) != phase.Reviewing {
		t.Fatalf("setup: the issue stands in %s, want reviewing, where X stands", issueAt(t, f.pool, j.key))
	}
	return j
}

// requestChanges applies a fresh request for changes of X's pull request at A's head before X's join
// ends: a maintainer's, or, where app, the review App's with no record of the daemon submitting it, so
// not the reviewer's own. It answers the tasks after it.
func (j firstJoin) requestChanges(t *testing.T, app bool) map[string]record.PlanTask {
	t.Helper()
	review := intake.PullRequestReview{Repo: j.pullX.Repo, Number: j.pullX.Number, ID: 1, SubmittedAt: stepClock.Add(time.Hour),
		State: "changes_requested", CommitID: j.a1, HeadSHA: j.a1, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	if app {
		review.Author, review.AuthorCanWrite = testReviewApp, false
	}
	result, err := joinWaitFactAnswered(t, j.f.pool, j.f.engine, "review-x", review)
	after := tasksOf(t, j.f.pool, j.f.engine, j.key)
	var evidence []record.Attestation
	seedRecord(t, j.f.pool, func(tx pgx.Tx) (err error) {
		evidence, err = record.NewStore().Attestations(t.Context(), tx, j.key, 1)
		return err
	})
	row := reviewerRowOf(t, j.f.pool, j.key, "x")
	x := after["x"]
	t.Logf("the review: error %v; refusal %+v; A = state %s, pass %d; X = state %s, place %+v, wait %q, join attempt %d, joined head %q; X's task_branch rows' attempts %v; X's reviewer's row: completed %t, decision %s; evidence %+v",
		err, result.Refusal, after["a"].State, after["a"].Counts.Pass, x.State, x.Place, x.StepWait, x.JoinAttempt, x.JoinedHead,
		joinRowAttempts(t, j.f.pool, j.key, "x"), row.Completed(), reviewDecision(row), evidence)
	if err != nil {
		t.Fatalf("the request for changes: %v", err)
	}
	return after
}

// passAAgain delivers A's returned start, and A's implementer passes A again at its same head.
func (j firstJoin) passAAgain(t *testing.T) map[string]record.PlanTask {
	t.Helper()
	deliverStart(t, j.f.pool, j.key, "a", claim.RoleImplementer)
	again := completedBy(t, j.key, claim.RoleImplementer, "impl-a", "a", "")
	again.Commit, again.HandoffRecord = j.a1, "a-again"
	again.Entry = taskRoleRun(t, j.f.pool, j.f.engine, j.key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation again at "+j.a1, j.apply("a-again", again))
	later := tasksOf(t, j.f.pool, j.f.engine, j.key)
	attempts := joinRowAttempts(t, j.f.pool, j.key, "x")
	row := reviewerRowOf(t, j.f.pool, j.key, "x")
	x := later["x"]
	t.Logf("after A passed again: A = state %s, passed head %q; X = state %s, place %+v, wait %q, join attempt %d, pass %d, joined head %q; X's task_branch rows' attempts %v; X's reviewer's row: completed %t, decision %s; X's starts %d",
		later["a"].State, later["a"].PassedHead, x.State, x.Place, x.StepWait, x.JoinAttempt, x.Counts.Pass, x.JoinedHead, attempts,
		row.Completed(), reviewDecision(row), len(taskStarts(t, j.f.pool, j.key, "x")))
	return later
}

// sentBack fails the test unless the request for changes took the attesting path the ruling keeps: A
// went back to its implementation, and X waits for its attestation at its first attempt with the
// joined head it had, its join's row the only one.
func (j firstJoin) sentBack(t *testing.T, after map[string]record.PlanTask) {
	t.Helper()
	x := after["x"]
	if after["a"].State != record.TaskRunning || x.State != record.TaskRunning || x.Place != stepPlace(1) ||
		x.StepWait != record.StepWaitAttestation || x.JoinAttempt != 1 || x.JoinedHead != j.before.JoinedHead {
		t.Fatalf("after the request for changes A = state %s; X = state %s, place %+v, wait %q, attempt %d, joined head %q; want A back at its implementation and X waiting for its attestation at %+v, attempt 1, joined head %q",
			after["a"].State, x.State, x.Place, x.StepWait, x.JoinAttempt, x.JoinedHead, stepPlace(1), j.before.JoinedHead)
	}
	if attempts := joinRowAttempts(t, j.f.pool, j.key, "x"); !slices.Equal(attempts, []int{1}) {
		t.Fatalf("after the request for changes X's task_branch rows' attempts are %v, want [1]", attempts)
	}
}

func TestARequestForChangesAtAnAttestersFirstJoin(t *testing.T) {
	t.Parallel()
	// The ruled clause: once A passes again, the settle joins X again at its reviewer, a join whose
	// row acts, and counts the pass.
	t.Run("X is joined again once A passes again", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		j.sentBack(t, j.requestChanges(t, false))
		later := j.passAAgain(t)
		x := later["x"]
		attempts := joinRowAttempts(t, j.f.pool, j.key, "x")
		if later["a"].State != record.TaskPassed || later["a"].PassedHead != j.a1 {
			t.Fatalf("A after its implementation again = state %s, passed head %q; want passed at %s", later["a"].State, later["a"].PassedHead, j.a1)
		}
		if x.State != record.TaskRunning || x.Place != stepPlace(1) || x.StepWait != record.StepWaitJoin || x.JoinAttempt != 2 ||
			x.Counts.Pass != 1 || !slices.Equal(attempts, []int{1, 2}) || !joinRowActs(x, attempts[len(attempts)-1]) {
			t.Errorf("X after A passed again = state %s, place %+v, wait %q, attempt %d, pass %d, rows %v; want it joined again at %+v, waiting for its join at attempt 2 with pass 1 and its row of attempt 2 acting: nothing else starts its reviewer",
				x.State, x.Place, x.StepWait, x.JoinAttempt, x.Counts.Pass, attempts, stepPlace(1))
		}
	})
	// Control: the rejection is what the ruling leaves alone. While A is back at its implementation its
	// join is not ready, so a settle leaves X waiting for its attestation.
	t.Run("X waits while A is back at its implementation", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		j.sentBack(t, j.requestChanges(t, false))
		settleOnce(t, j.f.pool, j.f.engine, j.key)
		after := tasksOf(t, j.f.pool, j.f.engine, j.key)
		x := after["x"]
		if attempts := joinRowAttempts(t, j.f.pool, j.key, "x"); after["a"].State != record.TaskRunning || x.StepWait != record.StepWaitAttestation ||
			x.JoinAttempt != 1 || x.Counts.Pass != 0 || !slices.Equal(attempts, []int{1}) {
			t.Errorf("after a settle with A = state %s, X = wait %q, attempt %d, pass %d, rows %v; want A at its implementation and X still waiting for its attestation at attempt 1, pass 0, rows [1]",
				after["a"].State, x.StepWait, x.JoinAttempt, x.Counts.Pass, attempts)
		}
	})
	// Control: the clause takes only a task with no joined head. With X's fixture head kept, the same
	// steps leave X waiting for its attestation after A passes again: the settle still skips it at the
	// reviewer's guard.
	t.Run("a joined head keeps X waiting for its attestation", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "head-x")
		j.sentBack(t, j.requestChanges(t, false))
		x := j.passAAgain(t)["x"]
		if attempts := joinRowAttempts(t, j.f.pool, j.key, "x"); x.StepWait != record.StepWaitAttestation || x.JoinAttempt != 1 ||
			x.Counts.Pass != 0 || x.JoinedHead != "head-x" || !slices.Equal(attempts, []int{1}) {
			t.Errorf("X with joined head head-x after A passed again = wait %q, attempt %d, pass %d, joined head %q, rows %v; want it still waiting for its attestation at attempt 1, pass 0, rows [1]",
				x.StepWait, x.JoinAttempt, x.Counts.Pass, x.JoinedHead, attempts)
		}
	})
	// Control, ClassifyJoinWait's: the review App's request for changes that is not the reviewer's own
	// decides nothing. X keeps its join wait, its row acts, and A is not sent back.
	t.Run("the review App's request for changes, not the reviewer's own", func(t *testing.T) {
		t.Parallel()
		j := newFirstJoin(t, "")
		after := j.requestChanges(t, true)
		x := after["x"]
		attempts := joinRowAttempts(t, j.f.pool, j.key, "x")
		if after["a"].State != record.TaskPassed || x.StepWait != record.StepWaitJoin || x.JoinAttempt != 1 ||
			len(attempts) == 0 || !joinRowActs(x, attempts[len(attempts)-1]) {
			t.Errorf("after the review App's request for changes A = state %s; X = wait %q, attempt %d, rows %v; want A passed and X still waiting for its join at attempt 1, its row acting",
				after["a"].State, x.StepWait, x.JoinAttempt, attempts)
		}
	})
}
