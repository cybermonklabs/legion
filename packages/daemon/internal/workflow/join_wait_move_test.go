package workflow

import (
	"strconv"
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

type rejoinedReviewer struct {
	f      *attestationFixture
	apply  func(id string, fact intake.Fact) intake.Result
	before record.PlanTask
	failed intake.HandoffComplete
}

// review is a maintainer's review of C's pull request at head, of state, with GitHub's review id.
func (r rejoinedReviewer) review(id int64, head, state, body string) intake.PullRequestReview {
	pr := r.f.pulls["c"]
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
		State: state, CommitID: head, HeadSHA: head, Author: "maintainer", AuthorCanWrite: true, Body: body}
}

// The correction must queue a new join; it cannot reuse the snapshot the reviewer failed.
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
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
	r.failed = reviewCompletion(t, f.pool, f.issue.Key, head, "fail")
	r.failed.HandoffRecord = "c-review"
	r.failed.Report = "A fails."
	r.failed.FailedTasks = []string{"a"}
	mustTake(t, "C's review failure", r.apply("c-review", r.failed))
	if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("setup: after the first request for changes A = %+v, C = %+v; want A back at its implementation and C waiting for its attestation", tasks["a"], tasks["c"])
	}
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
	if tasks["a"].PassedHead != again || r.before.State != record.TaskRunning || r.before.Place != stepPlace(1) || r.before.StepWait != record.StepWaitJoin || r.before.Counts.Pass != 1 {
		t.Fatalf("setup: after A passed again at %s, A's passed head %q, C = state %s, place %+v, wait %q, pass %d; want C joined again at its reviewer, waiting for its join",
			again, tasks["a"].PassedHead, r.before.State, r.before.Place, r.before.StepWait, r.before.Counts.Pass)
	}
	if issueAt(t, f.pool, f.issue.Key) != phase.Reviewing {
		t.Fatalf("setup: the issue stands in %s, want reviewing, where C stands", issueAt(t, f.pool, f.issue.Key))
	}
	return r
}

func TestJoinWaitMoveAGitHubApprovalAfterRejoiningDoesNotPassTheReview(t *testing.T) {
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
				mustSpend(t, "the mergeability read", r.apply("c-mergeability", intake.PullRequestMergeability{
					Repo: pullC.Repo, Number: pullC.Number, HeadSHA: tc.joined, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
			}
			joinEnds(t, f.pool, f.engine, key, "c")
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			before := tasksOf(t, f.pool, f.engine, key)["c"]
			if before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitNone || before.JoinedHead != tc.joined {
				t.Fatalf("C after its join = %+v, want an active reviewer at %s with no wait", before, tc.joined)
			}
			r.apply("approval", r.review(3, tc.joined, "approved", "Looks good."))
			after := tasksOf(t, f.pool, f.engine, key)
			if c := after["c"]; c.State != before.State || c.Place != before.Place || c.StepWait != before.StepWait ||
				c.JoinAttempt != before.JoinAttempt || c.PassedHead != before.PassedHead || after["z"].State != record.TaskWaiting {
				t.Fatalf("GitHub approval advanced the new review or its dependent: C = %+v, Z = %+v", c, after["z"])
			}
			if row := reviewerRowOf(t, f.pool, key, "c"); row.Decision != nil {
				t.Fatalf("GitHub approval decided the rejoined review: %+v", row.Decision)
			}

			done := reviewCompletion(t, f.pool, key, tc.joined, "pass")
			done.HandoffRecord = "c-review-new-join"
			mustTake(t, "the rejoined reviewer's completion", r.apply("c-review-new-join", done))
			if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State != record.TaskPassed || c.PassedHead != tc.joined {
				t.Fatalf("C after its review completion = %+v, want it passed at %s", c, tc.joined)
			}
		})
	}
}

func TestJoinWaitMoveTheRejoinedReviewRequiresACompletionFromItsNewRun(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", headOne)
	f, key := r.f, r.f.issue.Key
	joinEnds(t, f.pool, f.engine, key, "c")
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	done := reviewCompletion(t, f.pool, key, headOne, "pass")
	done.HandoffRecord = "c-review-new-join"
	if done.Entry <= r.failed.Entry {
		t.Fatalf("rejoined reviewer serves entry %d, want an entry after the failed run's %d", done.Entry, r.failed.Entry)
	}
	joined := tasksOf(t, f.pool, f.engine, key)
	if c := joined["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || c.JoinedHead != headOne {
		t.Fatalf("C after its join = %+v, want an active reviewer at %s", c, headOne)
	}

	r.apply("c-github-approval", joinWaitReviewersOwn(t, f.pool, f.engine, key, "c", f.pulls["c"], 2, "approved", headOne))
	old := r.failed
	old.HandoffRecord = "c-review-old-run"
	missing := done
	missing.Verdict = ""
	for _, tc := range []struct {
		id     string
		report intake.HandoffComplete
	}{
		{id: "old-entry", report: old},
		{id: "missing-verdict", report: missing},
	} {
		if result := r.apply(tc.id, tc.report); result.Refusal == nil {
			t.Fatalf("%s was not refused: %+v", tc.id, result)
		}
		state := tasksOf(t, f.pool, f.engine, key)
		if a, c := state["a"], state["c"]; a.State != record.TaskPassed || a.Counts.Pass != joined["a"].Counts.Pass ||
			c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone {
			t.Fatalf("%s moved the rejoined review or returned A: A = %+v, C = %+v", tc.id, a, c)
		}
		if row := reviewerRowOf(t, f.pool, key, "c"); row.Decision != nil {
			t.Fatalf("%s decided the rejoined review: %+v", tc.id, row.Decision)
		}
	}

	mustTake(t, "the current review completion", r.apply("c-review-new-join", done))
	final := tasksOf(t, f.pool, f.engine, key)
	if a, c := final["a"], final["c"]; a.State != record.TaskPassed || a.Counts.Pass != joined["a"].Counts.Pass ||
		c.State != record.TaskPassed || c.PassedHead != headOne {
		t.Fatalf("current completion should pass C without returning A: A = %+v, C = %+v", a, c)
	}
}

func TestJoinWaitMoveASecondReviewFailureJoinsAgainAfterTheInputIsFixed(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-c")
	f, apply, before, key := r.f, r.apply, r.before, r.f.issue.Key
	joinEnds(t, f.pool, f.engine, key, "c")
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	failure := reviewCompletion(t, f.pool, key, "head-c", "fail")
	failure.HandoffRecord = "c-review-second-failure"
	failure.Report = "Again."
	failure.FailedTasks = []string{"a"}
	mustTake(t, "the second reviewer's failure of A", apply("c-review-second-failure", failure))
	mid := tasksOf(t, f.pool, f.engine, key)
	if mid["a"].State != record.TaskRunning || mid["a"].Counts.Pass != 2 || mid["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("after the second review failure, A = %+v, C = %+v; want A returned twice and C waiting for its attestation", mid["a"], mid["c"])
	}
	start := deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	if startClaim(t, key, start) != agentClaim(t, key, "impl-a") || !strings.Contains(start.Task, failure.Report) ||
		!strings.Contains(start.Task, failure.Commit) {
		t.Fatalf("A's implementer did not receive the second review report and its head: %+v", start)
	}
	third := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	third.Commit, third.HandoffRecord = "head-a", "a-third"
	third.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))

	later := tasksOf(t, f.pool, f.engine, key)
	c := later["c"]
	attempts := joinRowAttempts(t, f.pool, key, "c")
	if c.Place != stepPlace(1) || c.JoinAttempt <= before.JoinAttempt ||
		len(attempts) == 0 || !joinRowActs(c, attempts[len(attempts)-1]) || later["z"].State != record.TaskWaiting {
		t.Fatalf("after A's fix C = %+v with join rows %v, Z = %+v; want a fresh acting join and Z still waiting", c, attempts, later["z"])
	}
	stale := intake.TaskJoined{Issue: key, Generation: f.issue.Generation, Task: "c", Branch: c.BranchOf(key), Needs: c.Needs,
		Attempt: before.JoinAttempt, Head: "head-c", Inputs: map[string]string{"a": "head-a"}, SourceHeads: map[string]string{"a": "head-a"}}
	joinFactSpent(t, "the old join result", apply("c-stale-join", stale))
	if after := tasksOf(t, f.pool, f.engine, key)["c"]; !joinRowActs(after, c.JoinAttempt) ||
		len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c")) != 0 {
		t.Fatalf("the stale join result released the reviewer: %+v", after)
	}
	joinEnds(t, f.pool, f.engine, key, "c")
	if starts := startsOfTask(t, f.pool, key, claim.RoleReviewer, "c"); len(starts) != 1 {
		t.Fatalf("the current join result queued %d reviews, want one", len(starts))
	}
}
