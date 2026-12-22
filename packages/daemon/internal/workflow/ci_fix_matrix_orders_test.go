package workflow

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const ciFixReviewFindings = "The reviewer found that the widget drops the final input."

// These are the eight orders in the approved design. A push by a fix must not restart the old
// review, and a decision about the old head must still count for that review, not the new head.
func TestVFixReviewOrderMatrix(t *testing.T) {
	for _, row := range []struct {
		name, decision, end string
		reviewFirst         bool
		next                claim.Role
		returns             int
	}{
		{"1_approve_during_fix_with_commit", "approved", ciFixNewHead, true, claim.RoleTester, 1},
		{"2_approve_during_fix_without_commit", "approved", ciFixHead, true, "", 0},
		{"3_request_changes_during_fix_with_commit", "changes_requested", ciFixNewHead, true, claim.RoleTester, 1},
		{"4_request_changes_during_fix_without_commit", "changes_requested", ciFixHead, true, claim.RoleTester, 1},
		{"5_approve_after_fix_with_commit", "approved", ciFixNewHead, false, claim.RoleTester, 1},
		{"6_request_changes_after_fix_with_commit", "changes_requested", ciFixNewHead, false, claim.RoleImplementer, 1},
		{"7_approve_after_fix_without_commit", "approved", ciFixHead, false, "", 0},
		{"8_request_changes_after_fix_without_commit", "changes_requested", ciFixHead, false, claim.RoleImplementer, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCIFixFixture(t, ciFixSteps())
			r.toReview()
			r.failCI(ciFixHead, ciFixCheck)
			fix := r.takeFix()
			r.assertReviewOpen()
			r.assertFixRecord(1, 2, ciFixCheck)
			if got := r.failureMessages(r.token(r.review), ciFixCheck, ciFixHead); got != 1 {
				t.Fatalf("the reviewer got %d notices of the fix's check and head, want 1", got)
			}
			if row.reviewFirst {
				r.endReview(row.decision)
				r.noStarts("the review ended while the fix was open")
				if row.decision == "changes_requested" && r.messagesNaming(r.token(fix), ciFixReviewFindings) != 1 {
					t.Fatal("the running fix did not get the requested changes once")
				}
			}
			r.endFix(fix, row.end, "pass", "fix-report")
			if !row.reviewFirst {
				r.assertReviewOpen()
				r.endReview(row.decision)
			}

			r.assertReturns(row.returns)
			review := taskRoleRow(t, r.pool, r.engine, r.issue.Key, ciFixTask, claim.RoleReviewer)
			if review.ReviewedHead != ciFixHead {
				t.Fatalf("the original review read %q; want its pinned head %s", review.ReviewedHead, ciFixHead)
			}
			switch row.next {
			case "":
				// Give the merge gate the ancestry read as well. It must still
				// wait for the failed CI job on this approved head.
				proveTaskHead(t, r.pool, r.engine, r.issue.Key, ciFixTask)
				r.noStarts("the original review passed, but CI was still failed")
				_, end := runRecords(t, r.pool, 3, 1)
				if end == nil || end.Result == nil || *end.Result != string(ResultPassed) {
					t.Fatalf("the no-commit fix lost the original review's pass: %+v", end)
				}
				r.states(ciFixHead, ciFixPassed(ciFixCheck))
				r.assertPastReview()
			case claim.RoleImplementer:
				start := r.nextAt(claim.RoleImplementer, 1, 3, row.end)
				if !strings.Contains(start.Task, ciFixReviewFindings) {
					t.Fatalf("the ordinary implementation return lost the review's findings: %q", start.Task)
				}
				r.assertFixRecord(1, 3, "")
				r.taken(start, row.end, "pass", "returned-code", nil)
				r.nextReview(row.end)
			case claim.RoleTester:
				r.nextReview(row.end)
			}
			r.assertReturns(row.returns)
		})
	}
}

func (r *ciFixFixture) endReview(state string) {
	r.t.Helper()
	r.reviews++
	r.taken(r.review, r.reviewHead, "", fmt.Sprintf("review-report-%d", r.reviews), nil)
	r.reviewEvent(fmt.Sprintf("review-decision-%d", r.reviews), r.reviews, state, r.reviewHead)
}

func (r *ciFixFixture) reviewEvent(id string, number int64, state, readHead string) {
	r.t.Helper()
	submitted := submittedAt(r.token(r.review), readHead, r.review.Entry)
	submitted.Session = "ses-ci-fix-reviewer"
	applyFactOf(r.t, r.pool, r.engine, "github", id, intake.PullRequestReview{
		Repo: r.pr.Repo, Number: r.pr.Number, ID: number, State: state, Author: testReviewApp,
		CommitID: readHead, HeadSHA: r.pr.HeadSHA, Body: ciFixReviewFindings,
		Submitted: submitted, SubmittedAt: stepClock.Add(time.Second),
	})
}

func TestFinalReviewBindsItsSlotWhileCoreSettlesTheMergeGate(t *testing.T) {
	r := newCIFixFixture(t, ciFixSteps())
	r.toReview()
	applyFactOf(t, r.pool, r.engine, "github", "clean-last-review", intake.PullRequestMergeability{
		Repo: r.pr.Repo, Number: r.pr.Number, Base: r.pr.Base, HeadSHA: ciFixHead, Mergeable: record.MergeabilityMergeable,
		MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded, ReviewsRequested: new(0),
		ReadAt: stepClock.Add(time.Second),
	})
	r.endReview("approved")
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		issue, err := r.engine.store.Issue(t.Context(), tx, r.issue.Key)
		if err != nil {
			return err
		}
		if issue == nil {
			t.Fatal("the reviewed issue is missing")
		}
		binding := issue.LiveSlotBinding()
		if binding == nil || binding.Head != ciFixHead || binding.ReviewEntry != r.review.Entry {
			t.Fatalf("effective last review did not bind slot to %s at entry %d: %+v", ciFixHead, r.review.Entry, binding)
		}
		return nil
	})
}

func (r *ciFixFixture) push(head string) {
	r.t.Helper()
	applyFactOf(r.t, r.pool, r.engine, "github", "synchronize-"+head, intake.PullRequestSynchronized{
		Repo: r.pr.Repo, Number: r.pr.Number, Branch: r.pr.Branch, Before: r.pr.HeadSHA, HeadSHA: head,
	})
	r.pr.HeadSHA = head
	if pr := pullRequestsOf(r.t, r.pool, r.issue.Key)[r.pr.Number]; pr.HeadSHA != head {
		r.t.Fatalf("the pull request's recorded head = %q, want %s", pr.HeadSHA, head)
	}
}

func (r *ciFixFixture) endFix(fix record.SuperviseRequest, head, verdict, report string) {
	r.t.Helper()
	if head != r.pr.HeadSHA {
		r.push(head)
	}
	r.taken(fix, head, verdict, report, nil)
}

func (r *ciFixFixture) noStarts(when string) {
	r.t.Helper()
	if starts := r.starts(); len(starts) != 0 {
		r.t.Fatalf("%s: queued starts %+v, want none", when, starts)
	}
}

func (r *ciFixFixture) assertReturns(want int) {
	r.t.Helper()
	if got := tasksOf(r.t, r.pool, r.engine, r.issue.Key)[ciFixTask].Counts.Pass; got != want {
		r.t.Fatalf("task returned %d times, want %d", got, want)
	}
}

func (r *ciFixFixture) assertPastReview() {
	r.t.Helper()
	task := tasksOf(r.t, r.pool, r.engine, r.issue.Key)[ciFixTask]
	if task.Place.Kind != record.PlaceMerge && task.Place.Kind != record.PlaceRetro && task.State != record.TaskDone {
		r.t.Fatalf("after CI passed, task did not advance beyond the approved review: %+v", task)
	}
}

func (r *ciFixFixture) nextAt(role claim.Role, place int, attempt int64, head string) record.SuperviseRequest {
	r.t.Helper()
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != role {
		r.t.Fatalf("after both attempts ended, queued starts %+v; want only %s at %s", starts, role, head)
	}
	if task := tasksOf(r.t, r.pool, r.engine, r.issue.Key)[ciFixTask]; task.Place != stepPlace(place) || task.State != record.TaskRunning {
		r.t.Fatalf("task = %+v, want it running at step %d", task, place)
	}
	start, _ := runRecords(r.t, r.pool, place, attempt)
	if start == nil || commitOf(start.StartCommit) != head {
		r.t.Fatalf("step %d attempt %d started as %+v, want it at %s", place, attempt, start, head)
	}
	return r.take(role)
}

func (r *ciFixFixture) nextReview(head string) {
	r.t.Helper()
	test := r.nextAt(claim.RoleTester, 2, 2, head)
	r.states(head, passOf(ciFixUnit, "tester"), ciFixPassed(ciFixCheck), ciFixPassed(ciFixCheckOther))
	r.taken(test, head, "pass", "next-test", &r.serial)
	review := r.nextAt(claim.RoleReviewer, 3, 2, head)
	if review.Entry <= r.review.Entry || !strings.Contains(review.Task, reviewedPartOf(ciFixHead)) {
		r.t.Fatalf("the next review did not name %s as the earlier review's commit: %+v", ciFixHead, review)
	}
}

// Read the Dispatch step record as serialized, so the whole matrix still compiles on the base
// without the fix record's new field.
func (r *ciFixFixture) assertFixRecord(place int, attempt int64, want string) {
	r.t.Helper()
	id := StepID(r.issue.Key, r.issue.Generation, record.StepPlace{Task: ciFixTask, Kind: record.PlaceStep, Place: place}, attempt)
	for _, row := range issueOutboxOf(r.t, r.pool, r.issue.Key, string(record.OutboxKindStepRecord)) {
		var write struct {
			record.StepRecord
			FixCheck string `json:"fixCheck"`
		}
		if err := json.Unmarshal(row.payload, &write); err != nil {
			r.t.Fatal(err)
		}
		if write.ID != id || !isStart(write.StepRecord) {
			continue
		}
		if write.FixCheck != want {
			r.t.Fatalf("Dispatch step record for step %d attempt %d names fix check %q, want %q", place, attempt, write.FixCheck, want)
		}
		if want != "" && commitOf(write.StartCommit) != r.pr.HeadSHA {
			r.t.Fatalf("fix attempt %d was recorded at %q, want %s", attempt, commitOf(write.StartCommit), r.pr.HeadSHA)
		}
		return
	}
	r.t.Fatalf("no Dispatch step start record for step %d attempt %d", place, attempt)
}
