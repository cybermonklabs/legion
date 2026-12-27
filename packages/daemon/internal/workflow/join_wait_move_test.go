package workflow

import (
	"context"
	"fmt"
	"reflect"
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

func joinWaitDecision(row record.PhaseRow) string {
	if row.Decision == nil {
		return "none"
	}
	return fmt.Sprintf("%s at %s (person %t)", row.Decision.State, row.Decision.Head, row.Decision.Person)
}

type rejoinedReviewer struct {
	f      *attestationFixture
	apply  func(id string, fact intake.Fact) intake.Result
	before record.PlanTask
}

func (r rejoinedReviewer) review(id int64, head, state, body string) intake.PullRequestReview {
	pr := r.f.pulls["c"]
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
		State: state, CommitID: head, HeadSHA: head, Author: "maintainer", AuthorCanWrite: true, Body: body}
}

func (r rejoinedReviewer) observe(t *testing.T, review intake.PullRequestReview) {
	t.Helper()
	f, key := r.f, r.f.issue.Key
	before := reviewerRowOf(t, f.pool, key, "c")
	tasks := tasksOf(t, f.pool, f.engine, key)
	mustTake(t, "the GitHub review observation", r.apply(fmt.Sprintf("c-review-observation-%d", review.ID), review))
	pr := storedPullRequest(t, f.pool, review.Repo, review.Number)
	if pr == nil || pr.ReviewSeen.ID != review.ID {
		t.Fatalf("review %d did not produce an observation on %s#%d: %+v", review.ID, review.Repo, review.Number, pr)
	}
	if after := reviewerRowOf(t, f.pool, key, "c"); !reflect.DeepEqual(after, before) ||
		!reflect.DeepEqual(tasksOf(t, f.pool, f.engine, key), tasks) {
		t.Fatalf("a GitHub observation changed the rejoined task or the reviewer's report: %+v", after)
	}
}

func returnJoinedInputFromRetainedReview(t *testing.T, r rejoinedReviewer, review intake.PullRequestReview) {
	t.Helper()
	f := r.f
	r.observe(t, review)
	seedRetainedTaskReview(t, f.pool, f.engine, f.issue.Key, "c", record.ReviewDecision{
		State: review.State, Head: review.CommitID, ReviewID: review.ID, Body: review.Body, Person: true,
	})
	onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		run, err := f.engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		check, _ := s.plan.TaskOf("c")
		input, _ := s.plan.TaskOf("a")
		if err := f.engine.store.PutAttestation(ctx, tx, record.Attestation{
			Issue: s.issue.Key, Generation: s.issue.Generation, Task: "a", Attester: "c", Position: row.StepPlace,
			Entry: run.Entry.Entry, Attempt: check.JoinAttempt, SourceHead: input.PassedHead, ReadHead: review.CommitID, Verdict: "fail",
		}); err != nil {
			return err
		}
		pull := f.pulls["c"]
		return f.engine.transition(ctx, tx, s, TriggerReviewRejected, record.TaskPlace{}, row, &pull, review.Body)
	})
}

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
	returnJoinedInputFromRetainedReview(t, r, first)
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
	if tasks["a"].PassedHead != again || r.before.State != record.TaskRunning || r.before.Place != stepPlace(1) ||
		r.before.StepWait != record.StepWaitNone || r.before.Counts.Pass != 1 || r.before.JoinedInputs["a"] != again ||
		r.before.JoinedHead != "" || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")) != 1 {
		t.Fatalf("after A passed again at %s, C = %+v with review row %+v; want one fresh review start with A pinned at %s",
			again, r.before, row, again)
	}
	if issueAt(t, f.pool, f.issue.Key) != phase.Reviewing {
		t.Fatalf("setup: the issue stands in %s, want reviewing, where C stands", issueAt(t, f.pool, f.issue.Key))
	}
	return r
}

// If this test fails because it is brittle, delete it.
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
				mustTake(t, "the reviewer's push to C's branch", r.apply("c-push", intake.PullRequestSynchronized{
					Repo: pullC.Repo, Number: pullC.Number, Branch: pullC.Branch, Before: pullC.HeadSHA, HeadSHA: tc.joined}))
				read := r.apply("c-mergeability", intake.PullRequestMergeability{Repo: pullC.Repo, Number: pullC.Number, HeadSHA: tc.joined,
					Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
				t.Logf("GitHub's mergeability answer for %s: %+v", tc.joined, read)
			}
			joined := tasksOf(t, f.pool, f.engine, key)
			row := reviewerRowOf(t, f.pool, key, "c")
			t.Logf("after C's join: issue in %s; C = state %s, place %+v, wait %q, joined head %q, joined inputs %v; C's reviewer starts %d; C's reviewer's row: commit %q, record %q, completed %t, decision %s; Z = state %s",
				issueAt(t, f.pool, key), joined["c"].State, joined["c"].Place, joined["c"].StepWait, joined["c"].JoinedHead, joined["c"].JoinedInputs,
				len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c")), row.HandoffCommit, row.HandoffRecord, row.Completed(), joinWaitDecision(row), joined["z"].State)
			if c := joined["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) ||
				c.StepWait != record.StepWaitNone || c.JoinedHead != "" || c.JoinedInputs["a"] != tc.again {
				t.Fatalf("C after restart = %+v; want a fresh review reading A at %s", c, tc.again)
			}
			approval := r.review(3, tc.joined, "approved", "Looks good.")
			r.observe(t, approval)
			seedRetainedTaskReview(t, f.pool, f.engine, key, "c", record.ReviewDecision{
				State: approval.State, Head: tc.joined, ReviewID: approval.ID, Body: approval.Body, Person: true,
			})
			after := tasksOf(t, f.pool, f.engine, key)
			row = reviewerRowOf(t, f.pool, key, "c")
			pull := storedPullRequest(t, f.pool, approval.Repo, approval.Number)
			if pull == nil || pull.HeadSHA != tc.joined || row.Completed() {
				t.Fatalf("the uncompleted reviewer and its current pull are missing: reviewer %+v, pull %+v", row, pull)
			}
			if round := f.engine.pullRound(phase.Reviewing, row, pull, true); round.outcome != roundOpen {
				t.Fatalf("the approval did not wait for C's report on the new join: %+v", round)
			}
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
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
			done.Commit, done.HandoffRecord = tc.joined, "c-review-new-join"
			done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
			done.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: done.Entry, Attempt: r.before.JoinAttempt,
				Head: tc.joined, Inputs: map[string]string{"a": tc.again}}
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

// If this test fails because it is brittle, delete it.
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
			joined := tasksOf(t, f.pool, f.engine, key)
			row := reviewerRowOf(t, f.pool, key, "c")
			t.Logf("after C's join: issue in %s; A = state %s, pass %d; C = state %s, place %+v, wait %q, joined head %q; C's reviewer's row: commit %q, record %q, completed %t, decision %s",
				issueAt(t, f.pool, key), joined["a"].State, joined["a"].Counts.Pass, joined["c"].State, joined["c"].Place, joined["c"].StepWait, joined["c"].JoinedHead,
				row.HandoffCommit, row.HandoffRecord, row.Completed(), joinWaitDecision(row))
			if c := joined["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) ||
				c.StepWait != record.StepWaitNone || c.JoinedHead != "" || c.JoinedInputs["a"] != "head-a" {
				t.Fatalf("C after restart = %+v; want a fresh review reading A at head-a", c)
			}
			passes := joined["a"].Counts.Pass
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			if approves {
				approval := joinWaitReviewersOwn(t, f.pool, f.engine, key, "c", f.pulls["c"], 2, "approved", headOne)
				r.observe(t, approval)
				seedRetainedTaskReview(t, f.pool, f.engine, key, "c", record.ReviewDecision{
					State: approval.State, Head: headOne, ReviewID: approval.ID, Body: approval.Body,
				})
				mid := tasksOf(t, f.pool, f.engine, key)
				row = reviewerRowOf(t, f.pool, key, "c")
				t.Logf("after the reviewer's own approval: C = state %s, wait %q, passed head %q; A = state %s, pass %d; C's reviewer's row: completed %t, decision %s",
					mid["c"].State, mid["c"].StepWait, mid["c"].PassedHead, mid["a"].State, mid["a"].Counts.Pass, row.Completed(), joinWaitDecision(row))
			}
			done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
			done.Commit, done.HandoffRecord = headOne, "c-review-new-join"
			done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
			done.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: done.Entry, Attempt: r.before.JoinAttempt,
				Head: headOne, Inputs: map[string]string{"a": "head-a"}}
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

// If this test fails because it is brittle, delete it.
func TestJoinWaitMoveTheRejoinedReviewersRequestForChangesJoinsItAgain(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-a")
	f, apply, before, key := r.f, r.apply, r.before, r.f.issue.Key
	returnJoinedInputFromRetainedReview(t, r, r.review(2, "head-a", "changes_requested", "Again."))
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
	if c := later["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone ||
		c.JoinAttempt != before.JoinAttempt+1 || c.JoinedInputs["a"] != "head-a" || len(joinRowsOf(t, f.pool, key)) != 0 {
		t.Errorf("C after A passed again = %+v; want a fresh review of head-a at attempt %d with no daemon branch rows", c, before.JoinAttempt+1)
	}
	if z := later["z"]; z.State != record.TaskWaiting {
		t.Errorf("Z after A passed again = state %s; want it waiting", z.State)
	}
}
