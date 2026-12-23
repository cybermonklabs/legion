package workflow

import (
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

// A task the settle joins again at its reviewer: the rejoin keeps of its reviewer's report only what
// that settle's rejoin reads (rejoinedRow), so no report or decision from before the rejoin decides the
// round of the new join.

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

var rejoinedFixtureStart = stepClock.Add(2 * time.Minute)

// rejoinedAtItsReviewer: C reviews A and implements nothing; Z needs C, so C does not merge. C's pull
// request stands at head (head-c, or a head spelled as GitHub spells one where a test needs the
// reviewer's own review, whose head is read from its Legion footer). A maintainer requests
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
	first := r.review(1, head, "changes_requested", "A fails.")
	// Receipt precedes the new round. With a fixed clock at stepClock, the request
	// would instead appear to have been submitted a minute after the rejoin.
	f.engine.cfg.Clock = func() time.Time { return first.SubmittedAt }
	mustTake(t, "the first request for changes", r.apply("review-1", first))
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
	f.engine.cfg.Clock = func() time.Time { return rejoinedFixtureStart }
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

// The rejoined reviewer's report after its join. C is joined again at its reviewer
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

// A request for changes during the rejoin's join. C, joined again at its reviewer
// (rejoinedAtItsReviewer, A passing again at its same head), waits for that join. A maintainer
// requests changes again before the join ends, which returns A and puts C in its attestation wait
// over its join wait. A's implementer then passes A again at head-a, and the settle of that pass must
// join C again, at a new attempt whose row acts, before anything after C starts: the completion C's
// reviewer's row keeps from before the rejoin triggers that rejoin (the core's settleAttestations),
// and the rejoin keeps it for that alone (rejoinedRow).
func TestJoinWaitMoveTheRejoinedReviewersRequestForChangesJoinsItAgain(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-c")
	f, apply, before, key := r.f, r.apply, r.before, r.f.issue.Key
	mustTake(t, "the second request for changes", apply("review-2", r.review(2, "head-c", "changes_requested", "Again.")))
	mid := tasksOf(t, f.pool, f.engine, key)
	row := reviewerRowOf(t, f.pool, key, "c")
	t.Logf("after the second request for changes: A = state %s, pass %d; C = state %s, place %+v, wait %q, join attempt %d; C's reviewer's row: commit %q, completed %t, decision %s",
		mid["a"].State, mid["a"].Counts.Pass, mid["c"].State, mid["c"].Place, mid["c"].StepWait, mid["c"].JoinAttempt, row.HandoffCommit,
		row.Completed(), joinWaitDecision(row))
	if mid["a"].State != record.TaskRunning || mid["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("setup: after the second request for changes A = state %s, C = wait %q; want A back at its implementation and C waiting for its attestation",
			mid["a"].State, mid["c"].StepWait)
	}
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	third := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	third.Commit, third.HandoffRecord = "head-a", "a-third"
	third.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))
	later := tasksOf(t, f.pool, f.engine, key)
	attempts := joinRowAttempts(t, f.pool, key, "c")
	last := 0
	if len(attempts) > 0 {
		last = attempts[len(attempts)-1]
	}
	t.Logf("after A passed again: A = state %s, passed head %q; C = state %s, place %+v, wait %q, join attempt %d, pass %d; C's task_branch rows' attempts %v (the last acts: %t); Z = state %s; Z's starts %d",
		later["a"].State, later["a"].PassedHead, later["c"].State, later["c"].Place, later["c"].StepWait, later["c"].JoinAttempt, later["c"].Counts.Pass,
		attempts, joinRowActs(later["c"], last), later["z"].State, len(taskStarts(t, f.pool, key, "z")))
	if c := later["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitJoin ||
		c.JoinAttempt <= before.JoinAttempt || !joinRowActs(c, last) {
		t.Errorf("C after A passed again = state %s, place %+v, wait %q, attempt %d; want it joined again at its reviewer at an attempt after %d, its row acting",
			c.State, c.Place, c.StepWait, c.JoinAttempt, before.JoinAttempt)
	}
	if z := later["z"]; z.State != record.TaskWaiting {
		t.Errorf("Z after A passed again = state %s; want it waiting", z.State)
	}
}
