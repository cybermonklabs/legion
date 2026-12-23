package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A held approval after a request for changes during the rejoin's join. C, joined again at its
// reviewer (rejoinedAtItsReviewer, A passing again at its same head), waits for that join. A
// maintainer requests changes again before the join ends, which returns A and puts C in its
// attestation wait over its join wait; then a maintainer approves C's head while C waits
// (approveAttestation holds a person's approval while any wait stands, so the decision stays on C's
// reviewer's row); then A's implementer passes A again at head-a. C's reviewer's row then holds only
// the completion the rejoin kept, no report on this join, so the settle joins C again, whatever the
// person decided, the held approval staying on the row; Z, which needs C, waits. C's join ends, its
// reviewer reports on the new join at head-c, and the held approval decides the round on that
// report: C passes at head-c. A settle that does not rejoin on such a row leaves C waiting for its
// attestation with nothing to start its reviewer.
func TestJoinWaitMoveAHeldApprovalAfterTheRejoinedReviewersRequestForChanges(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-a")
	f, apply, key := r.f, r.apply, r.f.issue.Key
	mustTake(t, "the second request for changes", apply("review-2", r.review(2, "head-a", "changes_requested", "Again.")))
	held := apply("review-3", r.review(3, "head-a", "approved", "Looks good."))
	mid := tasksOf(t, f.pool, f.engine, key)
	row := reviewerRowOf(t, f.pool, key, "c")
	t.Logf("after the held approval: result %+v (refusal %+v); A = state %s, pass %d; C = state %s, place %+v, wait %q, join attempt %d; C's reviewer's row: commit %q, record %q, completed %t, completed at %v, verdict %q, decision %s",
		held, held.Refusal, mid["a"].State, mid["a"].Counts.Pass, mid["c"].State, mid["c"].Place, mid["c"].StepWait, mid["c"].JoinAttempt,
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
	// The held approval decides the new round only when the restarted reviewer reports.
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
	done.Commit, done.HandoffRecord = "head-a", "c-review-new-join"
	done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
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

func TestADismissalLeavesTheReviewDecisionWhileReturningInputs(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		name := "dismiss the request that returned the inputs"
		if late {
			name = "replay a dismissed review while the inputs are away"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The new reviewer has not yet reported ancestry. Review A's exact head.
			r := rejoinedAtItsReviewer(t, "head-a", "head-a")
			f, key := r.f, r.f.issue.Key
			rejection := r.review(2, "head-a", "changes_requested", "Again.")
			mustTake(t, "the request that returns the inputs", r.apply("reject", rejection))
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
			r.apply("dismiss", cue)
			if late {
				// GitHub's newest review of the maintainer is the dismissed review 3, so request 2 no
				// longer counts, as when review 3 is delivered before its dismissal.
				r.apply("late-submission", dismissed)
				if d := reviewerRowOf(t, f.pool, key, "c").Decision; d != nil {
					t.Fatalf("decision while the inputs are away = %+v; want none", d)
				}
				return
			}
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; d == nil || d.State != "changes_requested" || d.ReviewID != rejection.ID {
				t.Fatalf("decision while the inputs are away = %+v; want request %d", d, rejection.ID)
			}
		})
	}
}

// C waits for its attestation after the maintainer's request for changes 2 returned A, and GitHub
// dismisses request 2, which the row keeps for the reviewer's handoff while C waits. C then leaves
// that wait other than at its join's end: the owner stops C; the owner stops C and A and a person's
// todo releases the stop; or A's repair passes while the issue's merged change verifies. GitHub then
// holds no standing review of the maintainer's, so the row no longer holds request 2. With no
// dismissal it still does.
func TestADismissedRequestLeavesWithTheAttestationWait(t *testing.T) {
	t.Parallel()
	for _, exit := range []string{"stop", "stop and release", "verifying"} {
		for _, dismiss := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s dismissed=%t", exit, dismiss), func(t *testing.T) {
				t.Parallel()
				// The new review has not yet reported ancestry. Put its pull request at A's
				// exact head so the request can return A without guessing what it contains.
				r := rejoinedAtItsReviewer(t, "head-a", "head-a")
				f, key := r.f, r.f.issue.Key
				rejection := r.review(2, "head-a", "changes_requested", "Again.")
				mustTake(t, "request 2 returns A", r.apply("review-2", rejection))
				if got := tasksOf(t, f.pool, f.engine, key)["c"].StepWait; got != record.StepWaitAttestation {
					t.Fatalf("setup: C waits %q; want attestation", got)
				}
				if dismiss {
					dismissal := rejection
					dismissal.State = "dismissed"
					r.apply("dismiss-2", dismissal)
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
						Seq: i.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: i.Title, Rank: i.Rank}))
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

// C has a saved legacy start at its tester's step, joined with its reviewer's. The reviewer
// already holds request 42. Recovering the start keeps the request unless GitHub dismissed it.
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
			if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) ||
				c.StepWait != record.StepWaitNone || c.JoinAttempt != 1 || c.JoinedHead != "" || c.JoinedInputs["a"] != "head-a" {
				t.Fatalf("C after settling the saved start = %+v; want its tester-first step running at attempt 1 with A pinned and no proved head", c)
			}
			for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
				if starts := startsOfTask(t, f.pool, key, role, "c"); len(starts) != 1 {
					t.Fatalf("C's %s starts after the settle = %+v; want one", role, starts)
				}
			}
			row := reviewerRowOf(t, f.pool, key, "c")
			if d := row.Decision; row.StepPlace != 2 || dismissed && d != nil ||
				!dismissed && (d == nil || d.ReviewID != 42 || d.State != "changes_requested" || d.Head != pr.HeadSHA || !d.Person) {
				t.Errorf("C's reviewer at step %d after the settle holds %+v; want request 42 only while GitHub has not dismissed it", row.StepPlace, d)
			}
		})
	}
}

// A maintainer approves C while it waits for repaired inputs. GitHub dismisses review 3 before
// or after the approval submission arrives. Once A passes again, C starts another review.
// Without dismissal, the approval passes C at head-a only when the new reviewer report arrives.
// With dismissal, that same report decides nothing in either delivery order.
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
			// At this point the new review has no ancestry report. Use A's exact head.
			r := rejoinedAtItsReviewer(t, "head-a", "head-a")
			f, apply, key := r.f, r.apply, r.f.issue.Key
			mustTake(t, "the second request for changes", apply("review-2", r.review(2, "head-a", "changes_requested", "Again.")))
			approval := r.review(3, "head-a", "approved", "Looks good.")
			dismissal := approval
			dismissal.State = "dismissed"
			switch variant {
			case "held":
				apply("review-3", approval)
			case "held then dismissed":
				apply("review-3", approval)
				apply("dismiss-3", dismissal)
			case "dismissed then held":
				apply("dismiss-3", dismissal)
				apply("review-3", approval)
			}
			if tasks := tasksOf(t, f.pool, f.engine, key); tasks["a"].State != record.TaskRunning ||
				tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("before A's repair, A = %+v, C = %+v; want A back at implementation and C waiting for attestation", tasks["a"], tasks["c"])
			}
			if d := reviewerRowOf(t, f.pool, key, "c").Decision; variant == "held" {
				if d == nil || d.ReviewID != approval.ID || d.State != "approved" || d.Head != "head-a" || !d.Person {
					t.Fatalf("C's reviewer holds %+v during the wait; want the maintainer's approval of head-a", d)
				}
			} else if d != nil && d.State == "approved" {
				t.Fatalf("C's reviewer still holds %+v after the dismissal", d)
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

// gateWait is M (implementer, then reviewer; merges; needs A, done) with a maintainer's approval of
// M's head (review 3) applied: the fixture, its apply, M's pull request and the approval.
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
	mustTake(t, "the approval", apply("review-3", approval))
	return f, apply, pr, approval
}

// reportAtTheGate delivers M's reviewer's report at M's head, after which M waits for attestation
// at its merge's gate until the read of its head answers.
func reportAtTheGate(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, pr record.PullRequest) {
	t.Helper()
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-m", "m", "")
	report.Commit, report.HandoffRecord = pr.HeadSHA, "m-review"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleReviewer).Entry.Entry
	apply("m-review", report)
}

// answerTheGate answers the queued read of M's head, where M still waits for attestation.
func answerTheGate(t *testing.T, f *attestationFixture, pr record.PullRequest) record.PlanTask {
	t.Helper()
	if read, queued := f.queuedRead("m"); queued && tasksOf(t, f.pool, f.engine, f.issue.Key)["m"].StepWait == record.StepWaitAttestation {
		f.answerRead(read, pr.HeadSHA, map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:m": pr.HeadSHA})
	}
	return tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
}

// GitHub dismisses the approval M waits at its merge's gate on, before or after M's reviewer
// reports. An approval leaves the row at once, also during the wait, so M does not go on to its
// merge on it: it stays at its reviewer's step with no decision. With no dismissal M goes on.
func TestAGateWaitDismissalClearsTheApprovalAtOnce(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"held", "dismissed before the report", "dismissed at the gate"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f, apply, pr, approval := gateWait(t)
			dismissal := approval
			dismissal.State = "dismissed"
			if variant == "dismissed before the report" {
				apply("dismiss-3", dismissal)
			}
			reportAtTheGate(t, f, apply, pr)
			if variant == "dismissed at the gate" {
				if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.StepWait != record.StepWaitAttestation || m.Place != stepPlace(2) {
					t.Fatalf("setup: M after the report = %+v; want it waiting for attestation at its reviewer's step", m)
				}
				apply("dismiss-3", dismissal)
			}
			m := answerTheGate(t, f, pr)
			decision := joinWaitDecision(reviewerRowOf(t, f.pool, f.issue.Key, "m"))
			t.Logf("end: M state %s, place %+v, wait %q; row decision %s", m.State, m.Place, m.StepWait, decision)
			if variant == "held" {
				if m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
					t.Errorf("M with no dismissal stands at %+v; want it at its merge", m.Place)
				}
				return
			}
			if decision != "none" || m.Place != stepPlace(2) {
				t.Errorf("M stands at %+v with row decision %s; want it at its reviewer's step with no decision", m.Place, decision)
			}
		})
	}
}

// While M waits at its merge's gate on review 3, the same maintainer submits review 5, and GitHub
// dismisses it. GitHub then counts no review of that maintainer's: its newest is the dismissed one
// (latestOpinionatedReviews holds none of theirs, reviewDecision is REVIEW_REQUIRED). So in each
// delivery order M neither goes back with a pass counted nor goes on to its merge on review 3: it
// stays at its reviewer's step with no decision, as after a dismissal of review 3 itself.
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
			if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.StepWait != record.StepWaitAttestation || m.Place != stepPlace(2) {
				t.Fatalf("setup: M after the report = %+v; want it waiting for attestation at its reviewer's step", m)
			}
			newer := approval
			newer.ID, newer.SubmittedAt, newer.State, newer.Body = 5, stepClock.Add(5*time.Minute), tc.state, "Review 5."
			dismissal := newer
			dismissal.State = "dismissed"
			facts := map[string]intake.PullRequestReview{"A": newer, "D": dismissal}
			for _, step := range strings.Fields(tc.order) {
				apply("review-5-"+step, facts[step])
			}
			m := answerTheGate(t, f, pr)
			if d := reviewerRowOf(t, f.pool, f.issue.Key, "m").Decision; d != nil {
				t.Errorf("row decision %+v after review 5 was dismissed; want none", d)
			}
			if m.Place != stepPlace(2) || m.Counts.Pass != 0 {
				t.Errorf("M = place %+v, pass %d; want it at its reviewer's step, no pass counted", m.Place, m.Counts.Pass)
			}
		})
	}
}
