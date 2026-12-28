package workflow

import (
	"context"
	"fmt"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// If this test fails because it is brittle, delete it.
func TestJoinWaitMoveAHeldApprovalAfterTheRejoinedReviewersRequestForChanges(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-a")
	f, apply, key := r.f, r.apply, r.f.issue.Key
	returnJoinedInputFromRetainedReview(t, r, r.review(2, "head-a", "changes_requested", "Again."))
	approval := r.review(3, "head-a", "approved", "Looks good.")
	r.observe(t, approval)
	seedRetainedTaskReview(t, f.pool, f.engine, key, "c", record.ReviewDecision{
		State: approval.State, Head: approval.CommitID, ReviewID: approval.ID, Body: approval.Body, Person: true,
	})
	mid := tasksOf(t, f.pool, f.engine, key)
	row := reviewerRowOf(t, f.pool, key, "c")
	t.Logf("after retaining the approval: A = state %s, pass %d; C = state %s, place %+v, wait %q, join attempt %d; C's reviewer's row: commit %q, record %q, completed %t, completed at %v, verdict %q, decision %s",
		mid["a"].State, mid["a"].Counts.Pass, mid["c"].State, mid["c"].Place, mid["c"].StepWait, mid["c"].JoinAttempt,
		row.HandoffCommit, row.HandoffRecord, row.Completed(), row.CompletedAt, row.Verdict, joinWaitDecision(row))
	if mid["a"].State != record.TaskRunning || mid["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("setup: after the second request for changes and the approval, A = state %s, C = wait %q; want A back at its implementation and C waiting for its attestation",
			mid["a"].State, mid["c"].StepWait)
	}
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	third := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
	third.Commit, third.HandoffRecord = "head-a", "a-third"
	third.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))
	later := tasksOf(t, f.pool, f.engine, key)
	row = reviewerRowOf(t, f.pool, key, "c")
	if c := later["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone ||
		c.JoinAttempt != mid["c"].JoinAttempt+1 || c.JoinedInputs["a"] != "head-a" || len(joinRowsOf(t, f.pool, key)) != 0 {
		t.Fatalf("C after A passed again = %+v; want a fresh review of head-a at attempt %d", c, mid["c"].JoinAttempt+1)
	}
	if z := later["z"]; z.State != record.TaskWaiting {
		t.Errorf("Z, which needs C, after A passed again = state %s; want it waiting", z.State)
	}
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
	done.Commit, done.HandoffRecord = "head-a", "c-review-new-join"
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
	done.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: done.Entry,
		Attempt: later["c"].JoinAttempt, Head: "head-a", Inputs: map[string]string{"a": "head-a"}}
	reported := r.apply("c-review-new-join", done)
	final := tasksOf(t, f.pool, f.engine, key)
	row = reviewerRowOf(t, f.pool, key, "c")
	t.Logf("after C's reviewer reported on the new join: result %+v (refusal %+v); C = state %s, place %+v, wait %q, passed head %q; C's reviewer's row: commit %q, record %q, decision %s; Z = state %s, starts %d",
		reported, reported.Refusal, final["c"].State, final["c"].Place, final["c"].StepWait, final["c"].PassedHead,
		row.HandoffCommit, row.HandoffRecord, joinWaitDecision(row), final["z"].State, len(taskStarts(t, f.pool, key, "z")))
	if c := final["c"]; c.State != record.TaskPassed || c.PassedHead != "head-a" {
		t.Errorf("C after its new review report = state %s, passed head %q; want it passed at head-a on the held approval",
			c.State, c.PassedHead)
	}
}

// INFRA-3570: a GitHub review or dismissal records its receipt only. The request for changes that returned the inputs
// is the decision Dispatch keeps; a dismissal or a late submission observed while the inputs are away changes it not.
func TestADismissalLeavesTheReviewDecisionWhileReturningInputs(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		name := "dismiss the request that returned the inputs"
		if late {
			name = "replay a dismissed review while the inputs are away"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rejoinedAtItsReviewer(t, "head-a", "head-a")
			f, key := r.f, r.f.issue.Key
			rejection := r.review(2, "head-a", "changes_requested", "Again.")
			returnJoinedInputFromRetainedReview(t, r, rejection)
			if got := tasksOf(t, f.pool, f.engine, key)["c"].StepWait; got != record.StepWaitAttestation {
				t.Fatalf("step wait = %q; want attestation", got)
			}
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; d == nil || d.ReviewID != rejection.ID {
				t.Fatalf("saved decision = %+v; want request %d", d, rejection.ID)
			}
			dismissed := rejection
			if late {
				dismissed = r.review(3, "head-a", "approved", "Looks good.")
			}
			cue := dismissed
			cue.State = "dismissed"
			mustTake(t, "the dismissal observation", r.apply("dismiss", cue))
			seen := rejection.ID
			if late {
				mustTake(t, "the late submission", r.apply("late-submission", dismissed))
				seen = dismissed.ID
			}
			pull := storedPullRequest(t, f.pool, cue.Repo, cue.Number)
			if pull == nil || pull.ReviewSeen.ID != seen || !slices.Equal(pull.DismissedReviewIDs, []int64{dismissed.ID}) {
				t.Fatalf("the pull request recorded %+v; want the receipt of review %d and the dismissal of review %d", pull, seen, dismissed.ID)
			}
			// On main the late case wanted no decision; on this line the dismissed approval decides nothing and the
			// request for changes stays.
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; d == nil || d.State != "changes_requested" || d.ReviewID != rejection.ID {
				t.Fatalf("decision while the inputs are away = %+v; want request %d", d, rejection.ID)
			}
			if got := tasksOf(t, f.pool, f.engine, key)["c"].StepWait; got != record.StepWaitAttestation {
				t.Fatalf("after the GitHub observations step wait = %q; want attestation", got)
			}
		})
	}
}

func TestADismissedRequestLeavesWithTheAttestationWait(t *testing.T) {
	t.Parallel()
	for _, exit := range []string{"stop", "stop and release", "verifying"} {
		for _, dismiss := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s dismissed=%t", exit, dismiss), func(t *testing.T) {
				t.Parallel()
				r := rejoinedAtItsReviewer(t, "head-a", "head-a")
				f, key := r.f, r.f.issue.Key
				rejection := r.review(2, "head-a", "changes_requested", "Again.")
				returnJoinedInputFromRetainedReview(t, r, rejection)
				if got := tasksOf(t, f.pool, f.engine, key)["c"].StepWait; got != record.StepWaitAttestation {
					t.Fatalf("setup: C waits %q; want attestation", got)
				}
				if dismiss {
					dismissal := rejection
					dismissal.State = "dismissed"
					mustTake(t, "the dismissal observation", r.apply("dismiss-2", dismissal))
					if pull := storedPullRequest(t, f.pool, dismissal.Repo, dismissal.Number); pull == nil || !slices.Contains(pull.DismissedReviewIDs, dismissal.ID) {
						t.Fatalf("the dismissal of review %d was not recorded: %+v", dismissal.ID, pull)
					}
				}
				switch exit {
				case "stop", "stop and release":
					mustTake(t, "the owner stops C", r.apply("stop-c", ownersStop(t, f.issue, "c")))
					if exit == "stop" {
						break
					}
					mustTake(t, "the owner stops A", r.apply("stop-a", ownersStop(t, f.issue, "a")))
					i := issueOf(t, f.pool, f.engine, key)
					mustTake(t, "a person's todo", r.apply("todo", intake.DispatchIssue{Key: key, ResolvedRepo: f.pulls["c"].Repo,
						Seq: i.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: i.Title, Rank: i.Rank,
						PersonActor: "a-person", StatusChanged: true}))
					if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State == record.TaskStopped {
						t.Fatalf("setup: the todo did not release C: %+v", c)
					}
				case "verifying":
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						ctx := t.Context()
						stored, err := f.engine.store.Plan(ctx, tx, key, 1)
						if err != nil {
							return err
						}
						z, _ := stored.TaskOf("z")
						if err := f.engine.store.MoveTask(ctx, tx, z.ID, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
							return err
						}
						_, err = tx.Exec(ctx, `update issues set issue_state = 'verifying' where key = $1`, key)
						return err
					})
					deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
					done := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
					done.Commit, done.HandoffRecord = "head-a", "a-third"
					done.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
					mustTake(t, "A's repair passes", r.apply("a-third", done))
					if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.StepWait != record.StepWaitVerifying {
						t.Fatalf("setup: C waits %q after A's repair; want verifying", c.StepWait)
					}
				}
				c := tasksOf(t, f.pool, f.engine, key)["c"]
				if c.StepWait == record.StepWaitAttestation {
					t.Fatalf("C still waits for its attestation: %+v", c)
				}
				d := reviewerRowOf(t, f.pool, key, "c").Decision
				if kept := d != nil && d.ReviewID == rejection.ID; kept == dismiss {
					t.Errorf("after C left its attestation wait (state %s, wait %q) the row holds %+v; want request 2 only with no dismissal",
						c.State, c.StepWait, d)
				}
			})
		}
	}
}

func TestATesterFirstJoinEndClearsADismissedRequest(t *testing.T) {
	t.Parallel()
	for _, dismissed := range []bool{false, true} {
		t.Run(fmt.Sprintf("dismissed=%t", dismissed), func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester", plan.JoinMark + "reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}, needs: []string{"a"},
					state: record.TaskWaiting})
			key, gen, pr := f.issue.Key, f.issue.Generation, f.pulls["c"]
			if dismissed {
				pr.DismissedReviewIDs = []int64{42}
				seedPR(t, f.pool, pr)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), f.engine.store
				if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, gen, "c"), stepPlace(1), record.TaskRunning); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, gen, "c", "", nil); err != nil {
					return err
				}
				row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 2,
					Decision: &record.ReviewDecision{State: "changes_requested", ReviewID: 42, Head: pr.HeadSHA, Person: true}}
				if err := records.PutPhase(ctx, tx, row); err != nil {
					return err
				}
				if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, gen, "c", stepClock); err != nil {
					return err
				}
				return records.KeepWaitedStart(ctx, tx, key, gen, "c", record.WaitedStart{StepWaitFrom: phase.Implementing, StartFirst: true})
			})
			standAsRows(t, f.pool, key)
			assertNothingStarted(t, f.pool, key, "c", stepPlace(1))
			assertNothingStarted(t, f.pool, key, "c", stepPlace(2))
			onTask(t, f.pool, f.engine, key, "c", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
				if s.walk.Wait != record.StepWaitJoin || !s.reviewRoundStands() ||
					s.walk.endingRole(s.walk.placePhase()) != claim.RoleTester || s.walk.joinedPlace(claim.RoleReviewer) != 2 {
					return fmt.Errorf("setup: C's join is no review round that ends at its tester's step")
				}
				return nil
			})
			if row := reviewerRowOf(t, f.pool, key, "c"); row.StepPlace != 2 || row.Decision == nil || row.Decision.ReviewID != 42 {
				t.Fatalf("setup: C's reviewer at step 2 did not hold request 42: %+v", row)
			}
			settleOnce(t, f.pool, f.engine, key)
			if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone {
				t.Fatalf("C after settling the saved start = %+v; want it running at step 1: the upgrade preserves a task that began", c)
			}
			if starts := startsOfTask(t, f.pool, key, claim.RoleTester, "c"); len(starts) != 1 {
				t.Fatalf("C's tester starts after the settle = %+v; want the one its saved start resumes", starts)
			}
			if starts := startsOfTask(t, f.pool, key, claim.RoleReviewer, "c"); len(starts) != 1 {
				t.Fatalf("C's reviewer starts after the settle = %+v; want the one of its review round at step 2", starts)
			}
			row := reviewerRowOf(t, f.pool, key, "c")
			if d := row.Decision; row.StepPlace != 2 || dismissed && d != nil ||
				!dismissed && (d == nil || d.ReviewID != 42 || d.State != "changes_requested" || d.Head != pr.HeadSHA || !d.Person) {
				t.Errorf("C's reviewer at step %d after the settle holds %+v; want request 42 only while GitHub has not dismissed it", row.StepPlace, d)
			}
		})
	}
}

func TestJoinWaitMoveADismissedHeldApprovalPassesNothing(t *testing.T) {
	t.Parallel()
	type end struct {
		state    record.TaskState
		passed   string
		decision string
	}
	ends := map[string]end{}
	for _, variant := range []string{"held", "held then dismissed", "dismissed then held"} {
		t.Run(variant, func(t *testing.T) {
			r := rejoinedAtItsReviewer(t, "head-a", "head-a")
			f, apply, key := r.f, r.apply, r.f.issue.Key
			returnJoinedInputFromRetainedReview(t, r, r.review(2, "head-a", "changes_requested", "Again."))
			approval := r.review(3, "head-a", "approved", "Looks good.")
			dismissal := approval
			dismissal.State = "dismissed"
			if variant == "dismissed then held" {
				mustTake(t, "dismissal before the late approval", apply("dismiss-3", dismissal))
				requireObservedDismissal(t, f.pool, dismissal)
			}
			r.observe(t, approval)
			seedRetainedTaskReview(t, f.pool, f.engine, key, "c", record.ReviewDecision{
				State: approval.State, Head: approval.CommitID, ReviewID: approval.ID, Body: approval.Body, Person: true,
			})
			if variant == "held then dismissed" {
				mustTake(t, "dismissal after the held approval", apply("dismiss-3", dismissal))
				requireObservedDismissal(t, f.pool, dismissal)
			}
			if tasks := tasksOf(t, f.pool, f.engine, key); tasks["a"].State != record.TaskRunning ||
				tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("before A's repair, A = %+v, C = %+v; want A back at implementation and C waiting for attestation", tasks["a"], tasks["c"])
			}
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; d == nil || d.ReviewID != approval.ID ||
				d.State != "approved" || d.Head != "head-a" || !d.Person {
				t.Fatalf("C's saved review during the input wait = %+v; want approval %d at head-a until recovery", d, approval.ID)
			}
			deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
			third := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
			third.Commit, third.HandoffRecord = "head-a", "a-third"
			third.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "A's implementation a third time at head-a", apply("a-third", third))
			restarted := tasksOf(t, f.pool, f.engine, key)["c"]
			if restarted.State != record.TaskRunning || restarted.Place != stepPlace(1) || restarted.StepWait != record.StepWaitNone ||
				restarted.JoinAttempt != r.before.JoinAttempt+1 || restarted.JoinedHead != "" || restarted.JoinedInputs["a"] != "head-a" ||
				len(joinRowsOf(t, f.pool, key)) != 0 {
				t.Fatalf("C after A's repair = %+v; want a fresh reviewer start on head-a at attempt %d without daemon branch preparation",
					restarted, r.before.JoinAttempt+1)
			}
			joined := joinWaitDecision(reviewerRowOf(t, f.pool, key, "c"))
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
			done.Commit, done.HandoffRecord = "head-a", "c-review-new-join"
			done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
			done.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: done.Entry, Attempt: restarted.JoinAttempt,
				Head: "head-a", Inputs: map[string]string{"a": "head-a"}}
			reported := apply("c-review-new-join", done)
			mustTake(t, "C's review on the new attempt", reported)
			c := tasksOf(t, f.pool, f.engine, key)["c"]
			row := reviewerRowOf(t, f.pool, key, "c")
			if row.HandoffCommit != "head-a" || row.HandoffRecord != "c-review-new-join" || c.JoinedHead != "head-a" {
				t.Fatalf("C's new report was not recorded with its proved head: C = %+v, reviewer row = %+v", c, row)
			}
			e := end{c.State, c.PassedHead, joinWaitDecision(row)}
			ends[variant] = e
			t.Logf("C's reviewer's row after C's join: decision %s; after its report (refusal %+v): C %+v", joined, reported.Refusal, e)
			if variant == "held" {
				if e.state != record.TaskPassed || e.passed != "head-a" {
					t.Errorf("C with no dismissal = %+v; want it passed at head-a on the held approval", e)
				}
				return
			}
			if joined != "none" {
				t.Errorf("C's reviewer's row after C's join holds %s; want the dismissed approval cleared", joined)
			}
			if e.state != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || e.passed != "" || e.decision != "none" {
				t.Errorf("C after reporting on a dismissed approval = %+v, place %+v, wait %q; want it still reviewing with no passed head or decision",
					e, c.Place, c.StepWait)
			}
		})
	}
	if a, b := ends["held then dismissed"], ends["dismissed then held"]; a != b {
		t.Errorf("the end depends on the delivery order: held then dismissed = %+v; dismissed then held = %+v", a, b)
	}
}

func requireObservedDismissal(t *testing.T, pool *pgxpool.Pool, dismissal intake.PullRequestReview) {
	t.Helper()
	pr := storedPullRequest(t, pool, dismissal.Repo, dismissal.Number)
	if pr == nil || !slices.Equal(pr.DismissedReviewIDs, []int64{dismissal.ID}) {
		t.Fatalf("the GitHub dismissal of approval %d was not observed exactly once: %+v", dismissal.ID, pr)
	}
}

// gateWait readies M's reviewer's step with a writer's approval of M's head on the reviewer's row, the way this line's
// ported tests do: the GitHub review is observed, then the decision Dispatch keeps for it is seeded.
func gateWait(t *testing.T) (*attestationFixture, func(string, intake.Fact) intake.Result, record.PullRequest, intake.PullRequestReview) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-m", "rev-m"}, needs: []string{"a"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m")
	})
	apply := applyFactsRaw(t, f.pool, f.engine)
	pr := f.pulls["m"]
	approval := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 3, SubmittedAt: stepClock.Add(3 * time.Minute),
		State: "approved", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "Looks good."}
	observeTaskReview(t, f.pool, f.engine, f.issue.Key, "m", approval)
	seedRetainedTaskReview(t, f.pool, f.engine, f.issue.Key, "m", record.ReviewDecision{
		State: approval.State, Head: approval.CommitID, ReviewID: approval.ID, Body: approval.Body, Person: true,
	})
	return f, apply, pr, approval
}

func reportAtTheGate(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, pr record.PullRequest) {
	t.Helper()
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-m", "m", "")
	report.Commit, report.HandoffRecord = pr.HeadSHA, "m-review"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleReviewer).Entry.Entry
	apply("m-review", report)
}

func answerTheGate(t *testing.T, f *attestationFixture, pr record.PullRequest) record.PlanTask {
	t.Helper()
	if read, queued := f.queuedRead("m"); queued && tasksOf(t, f.pool, f.engine, f.issue.Key)["m"].StepWait == record.StepWaitAttestation {
		f.answerRead(read, pr.HeadSHA, map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:m": pr.HeadSHA})
	}
	return tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
}

func waitsAtTheGate(t *testing.T, f *attestationFixture, when string) {
	t.Helper()
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.StepWait != record.StepWaitAttestation || m.Place != stepPlace(2) {
		t.Fatalf("setup: M %s = %+v; want it waiting for attestation at its reviewer's step", when, m)
	}
}

// Main's ruling on the attestation gate: a GitHub dismissal, or a request for changes, does not by itself erase the
// Dispatch pass, so the gate passes M to its merge on the recorded approval. INFRA-3570's verification.md names this
// in its blocks v-approval-commit (cases 5 and 6: Dispatch keeps each pass) and v-review-pass (the GitHub request for
// changes and dismissal do not alter the report). GitHub's own protected gate still applies to the merge; these tests
// do not reach it. The dismissal cases are main's cases; they fail where a dismissal resets the approval, as main's
// engine does.
func TestAGateWaitDismissalKeepsTheDispatchPass(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"held", "dismissed before the report", "dismissed at the gate"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f, apply, pr, approval := gateWait(t)
			dismissal := approval
			dismissal.State = "dismissed"
			dismiss := func() {
				t.Helper()
				mustTake(t, "GitHub's dismissal of approval 3", apply("dismiss-3", dismissal))
				requireObservedDismissal(t, f.pool, dismissal)
			}
			if variant == "dismissed before the report" {
				dismiss()
			}
			reportAtTheGate(t, f, apply, pr)
			if variant == "dismissed at the gate" {
				waitsAtTheGate(t, f, "after the report")
				dismiss()
			}
			m := answerTheGate(t, f, pr)
			row := reviewerRowOf(t, f.pool, f.issue.Key, "m")
			t.Logf("end: M state %s, place %+v, wait %q; reviewer's report at %q; row decision %s",
				m.State, m.Place, m.StepWait, row.HandoffCommit, joinWaitDecision(row))
			if m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) || row.HandoffCommit != pr.HeadSHA {
				t.Errorf("%s: M stands at %+v with its reviewer's report at %q; want the Dispatch pass at %s kept and M at its merge",
					variant, m.Place, row.HandoffCommit, pr.HeadSHA)
			}
		})
	}
}

// A later GitHub submission and its dismissal at the gate decide nothing: the gate passes M to its merge on approval 3,
// which stays on the reviewer's row (Main's ruling on the attestation gate; see TestAGateWaitDismissalKeepsTheDispatchPass).
// These are main's cases; the request for changes fails where it resets the approval.
func TestADismissedSubmissionDeliveredLateDecidesNothingAtTheGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, state, order string }{
		{"request for changes, dismissal first", "changes_requested", "D A"},
		{"approval, dismissal first", "approved", "D A"},
		{"approval, submission first", "approved", "A D"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, apply, pr, approval := gateWait(t)
			reportAtTheGate(t, f, apply, pr)
			waitsAtTheGate(t, f, "after the report")
			newer := approval
			newer.ID, newer.SubmittedAt, newer.State, newer.Body = 5, stepClock.Add(5*time.Minute), tc.state, "Review 5."
			dismissal := newer
			dismissal.State = "dismissed"
			facts := map[string]intake.PullRequestReview{"A": newer, "D": dismissal}
			for _, step := range strings.Fields(tc.order) {
				mustTake(t, "GitHub's review 5 "+step, apply("review-5-"+step, facts[step]))
			}
			requireObservedDismissal(t, f.pool, dismissal)
			m := answerTheGate(t, f, pr)
			row := reviewerRowOf(t, f.pool, f.issue.Key, "m")
			t.Logf("end: M state %s, place %+v, wait %q, pass %d; row decision %s", m.State, m.Place, m.StepWait, m.Counts.Pass, joinWaitDecision(row))
			if d := row.Decision; d == nil || d.State != "approved" || d.ReviewID != approval.ID {
				t.Errorf("row decision %+v after review 5 and its dismissal; want approval %d kept", d, approval.ID)
			}
			if m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) || m.Counts.Pass != 0 {
				t.Errorf("M = place %+v, pass %d; want it at its merge on approval %d, no return counted", m.Place, m.Counts.Pass, approval.ID)
			}
			if stored := storedPullRequest(t, f.pool, pr.Repo, pr.Number); stored == nil || stored.ReviewSeen.ID != newer.ID {
				t.Errorf("M's pull request = %+v; want only the receipt of review %d recorded", stored, newer.ID)
			}
		})
	}
}

// readAtTheGate answers M's queued ancestry read with the branch at head holding found, read against sources, and
// returns the engine's answer.
func readAtTheGate(t *testing.T, f *attestationFixture, head string, sources, found map[string]string) intake.Result {
	t.Helper()
	read, queued := f.queuedRead("m")
	if !queued {
		t.Fatal("setup: no ancestry read of M's head was queued at the gate")
	}
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	return applyFactsRaw(t, f.pool, f.engine)("read-m-"+head, intake.TaskJoined{Issue: f.issue.Key, Generation: read.Generation, Task: "m",
		Branch: m.BranchOf(f.issue.Key), Needs: m.Needs, Attempt: read.Attempt, Head: head, Inputs: found, SourceHeads: sources,
		ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry})
}

// Apart from Main's ruling above, the gate still turns back a pass it can no longer carry: a new head of M after the
// reviewer's pass, inputs that changed under the pass, and the approval withdrawn from the reviewer's row in Dispatch.
// The control is the same fixture with none of these: it reaches the merge. For a new head this test checks only the
// gate's own refusal of the read and that M does not merge; the return of the task after a new head is another test's.
func TestTheGateTurnsBackAPassItsHeadItsInputsOrDispatchNoLongerHold(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"control", "a new head of M", "inputs changed during the read", "a reviewed head that lacks an input",
		"the Dispatch approval withdrawn"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f, apply, pr, _ := gateWait(t)
			reportAtTheGate(t, f, apply, pr)
			waitsAtTheGate(t, f, "after the report")
			head, sources, found := pr.HeadSHA, map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:m": pr.HeadSHA}
			refusal := ""
			switch variant {
			case "a new head of M":
				synchronizeTo(t, apply, pr, "push-m2", pr.HeadSHA, "head-m2", stepClock.Add(6*time.Minute))
				head, found["head:m"], refusal = "head-m2", "head-m2", "The branch head has no last-step pass"
			case "inputs changed during the read":
				sources["a"], found["a"], refusal = "head-a0", "head-a0", "the inputs changed during the ancestry read"
			case "a reviewed head that lacks an input":
				delete(found, "a")
			case "the Dispatch approval withdrawn":
				row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleReviewer)
				row.Decision = nil
				seedPhase(t, f.pool, row)
			}
			result := readAtTheGate(t, f, head, sources, found)
			m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
			row := reviewerRowOf(t, f.pool, f.issue.Key, "m")
			t.Logf("end: read refusal %+v; M state %s, place %+v, wait %q, pass %d; reviewer's report at %q; row decision %s",
				result.Refusal, m.State, m.Place, m.StepWait, m.Counts.Pass, row.HandoffCommit, joinWaitDecision(row))
			if variant == "control" {
				if result.Refusal != nil || m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
					t.Fatalf("control: read refusal %+v, M at %+v; want the read taken and M at its merge", result.Refusal, m.Place)
				}
				return
			}
			if m.Place == (record.TaskPlace{Kind: record.PlaceMerge}) || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) != 0 {
				t.Errorf("%s: M went to its merge; want the gate to turn the reviewer's pass back", variant)
			}
			switch {
			case refusal != "":
				if result.Refusal == nil || result.Refusal.Code != "ATTESTATION_STALE_READ" || !strings.Contains(result.Refusal.Message, refusal) {
					t.Errorf("%s: read refusal %+v; want ATTESTATION_STALE_READ: %s", variant, result.Refusal, refusal)
				}
			case variant == "a reviewed head that lacks an input":
				if m.State != record.TaskRunning || m.Place != stepPlace(1) || m.StepWait != record.StepWaitNone || m.Counts.Pass != 1 {
					t.Errorf("M after the read lacked A = %+v; want it running at its implementation step, one pass counted", m)
				}
			default:
				if result.Refusal != nil || m.Place != stepPlace(2) || m.StepWait != record.StepWaitAttestation {
					t.Errorf("%s: read refusal %+v, M at %+v wait %q; want the read taken and M held at its reviewer's step",
						variant, result.Refusal, m.Place, m.StepWait)
				}
			}
		})
	}
}
