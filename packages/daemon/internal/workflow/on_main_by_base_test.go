package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedPassedHeadOnBase records that the base of task's branch holds its passed head, head: the
// answer of the read of the base, by which the task's work is already on main with its own pull
// request open (R7: "a person merged it outside Legion's merge").
func seedPassedHeadOnBase(t *testing.T, f *attestationFixture, task, head string) {
	t.Helper()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		wrote, err := recordHeldOnBase(t.Context(), tx, f.engine.store, f.issue.Key, 1, task, head)
		if err == nil && !wrote {
			t.Fatalf("the base ancestry of %s at %s was not recorded", task, head)
		}
		return err
	})
}

// recordHeldOnBase records in tx the answer of a read of the base of task of issue at generation:
// that the base its pull request targets now (record.ReadTaskBase) holds head, its passed head, at
// a commit of that base, read at the task's epoch. It answers whether the record wrote it.
func recordHeldOnBase(ctx context.Context, tx pgx.Tx, store record.Store, issue string, generation uint64, task, head string) (bool, error) {
	stored, err := store.Plan(ctx, tx, issue, generation)
	if err != nil {
		return false, err
	}
	row, ok := stored.TaskOf(task)
	if !ok {
		return false, fmt.Errorf("the plan of %s at generation %d holds no task %s", issue, generation, task)
	}
	held, err := store.Issue(ctx, tx, issue)
	if err != nil || held == nil {
		return false, fmt.Errorf("read issue %s: %v", issue, err)
	}
	base, err := record.ReadTaskBase(ctx, tx, store, *held, stored, row)
	if err != nil {
		return false, err
	}
	return store.RecordBaseAncestry(ctx, tx, issue, generation, task, record.BaseAncestry{Head: head, Repo: held.Repo, Branch: base,
		Tip: "tip-of-" + base, Epoch: row.BaseAncestryEpoch, Held: true})
}

// C reviews A alone. A passed at head-a, its own pull request is open, and the base of its branch
// holds head-a, so A's work is already on main. A maintainer requests changes on C's review, naming
// A: no return can take A's work back, so nothing is returned, A keeps its place and its pass, C
// does not wait for an attestation, and C's reviewer is told once that the failure is main's.
//
// The control has no answer of the read of the base: A's work is not on main, so A returns to its
// implementer once and C waits for its attestation.
//
// The fault it catches is work on main read by its own pull request alone, so a person's merge of it
// outside Legion's merge is sent back.
func TestARejectedReviewOfWorkWhosePassedHeadTheBaseHoldsReturnsNothing(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "a's passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.PassedHead != "head-a" || f.pulls["a"].State != record.PullRequestOpen {
				t.Fatalf("seeded A = %+v with its pull request %s, want it passed at head-a with its pull request open", a, f.pulls["a"].State)
			}
			if onBase {
				seedPassedHeadOnBase(t, f, "a", "head-a")
			}
			implementers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a"))
			pr := f.pulls["c"]
			mustTake(t, "the rejection naming A", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
				State: "changes_requested", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			told := 0
			for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
				if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "failure is main's") &&
					strings.Contains(message.Body, "Complete this step with its failure, naming those tasks") {
					told++
				}
			}
			started := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")) - implementers
			if !onBase {
				if a, c := tasks["a"], tasks["c"]; a.State != record.TaskRunning || a.Counts.Pass != 1 || c.StepWait != record.StepWaitAttestation || told != 0 {
					t.Fatalf("with A's work not on main, A = %+v and C = %+v, C's reviewer told %d times; want A returned once, C waiting for its attestation, nothing told", a, c, told)
				}
				return
			}
			if a := tasks["a"]; a.State != record.TaskPassed || a.Place != stepPlace(1) || a.Counts.Pass != 0 || started != 0 {
				t.Fatalf("A, whose passed head the base holds, after the rejection = %+v with %d implementer starts; want it passed at its place, not returned", a, started)
			}
			if c := tasks["c"]; c.StepWait == record.StepWaitAttestation {
				t.Fatalf("C after the rejection of work on main = %+v, want no wait for an attestation no return will bring", c)
			}
			if told != 1 {
				t.Fatalf("C's reviewer was told %d times that the failure is main's, want once: %+v", told, attestationMessages(t, f.pool, f.issue.Key))
			}
		})
	}
}

// D merges and waits at the merge's gate at head-d, and D's own pull request merged, so the gate
// opens on the other tasks alone. X, which D needs, passed at head-x, its own pull request is open,
// and the base of its branch holds head-x: X's work is already on main, so X stands as merged and
// holds D no more. D goes past the gate, and the merge that took its work moves the issue to
// verifying.
//
// The control has no answer of the read of the base: X's work is not on main and X is not done, so
// D's gate stays shut and the issue stays in the workflow.
//
// The fault it catches is an input on main read by its own pull request alone, which holds the
// merge's gate shut for ever after a person merged that input outside Legion's merge.
func TestAnInputWhosePassedHeadTheBaseHoldsIsDoneForTheMergesGate(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "x's passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"x"}, state: record.TaskRunning, place: stepPlace(2)})
			if x := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]; x.PassedHead != "head-x" || f.pulls["x"].State != record.PullRequestOpen {
				t.Fatalf("seeded X = %+v with its pull request %s, want it passed at head-x with its pull request open", x, f.pulls["x"].State)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
					return err
				}
				since := stepClock
				return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
			})
			if onBase {
				seedPassedHeadOnBase(t, f, "x", "head-x")
			}
			pr := f.pulls["d"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
			})
			d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
			at := issueAt(t, f.pool, f.issue.Key)
			if !onBase {
				if d.Place != stepPlace(2) || d.StepWait != record.StepWaitAttestation || at == phase.Verifying {
					t.Fatalf("with X's work not on main, D = %+v and %s stands in %s; want D waiting at the merge's gate, the issue not verifying", d, f.issue.Key, at)
				}
				return
			}
			if d.Place == stepPlace(2) || d.Place == stepPlace(1) || d.Counts.Pass != 0 {
				t.Fatalf("D, whose one input X stands on main, = %+v; want it past the merge's gate, not returned", d)
			}
			issueStandsIn(t, f.pool, f.issue.Key, phase.Verifying)
		})
	}
}

// C implements, and its reviewer reviews it. C's implementer passed at the head of C's own pull
// request, which stays open, and the base of C's branch holds that head: a person merged C's work
// outside Legion's merge, so it is already on main (R7). A maintainer requests changes on C's own
// pull request. A rejection of a task whose own work is on main returns nothing (#11144, the core's
// rejectedAttestation, which reads onMain both ways), so C keeps its place and its pass and waits
// for nothing, and C's reviewer is told once, in the core's words (failureOnMainWords), to complete
// the step with its failure, which records a defect of the task (R7).
//
// The control has no answer of the read of the base: C's work is not on main, so the rejection
// sends C back to its implementer, one pass counted, and tells nothing.
//
// The fault it catches is the own merge read alone (record.IssueMerged of the round's own pull
// request), which sends work a person merged outside Legion's merge back to its implementer.
func TestARejectionOfATaskWhosePassedHeadTheBaseHoldsReturnsNothing(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "c's passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			pr := f.pulls["c"]
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", pr.HeadSHA)
			})
			if onBase {
				seedPassedHeadOnBase(t, f, "c", pr.HeadSHA)
			}
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if before.PassedHead != pr.HeadSHA || pr.State != record.PullRequestOpen {
				t.Fatalf("seeded C = %+v with its pull request %s, want it passed at %s with its pull request open", before, pr.State, pr.HeadSHA)
			}
			mustTake(t, "the request for changes on C's own pull request", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{
				Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA,
				Author: "maintainer", AuthorCanWrite: true, Body: "C fails."}))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			told := ownOnMainTells(t, f)
			if !onBase {
				if c.Place != stepPlace(1) || c.Counts.Pass != before.Counts.Pass+1 || len(told) != 0 {
					t.Fatalf("with C's work not on main, after the rejection C = place %+v, pass %d (was %d), told %q; "+
						"want it sent back to its implementer, one pass counted, nothing told", c.Place, c.Counts.Pass, before.Counts.Pass, told)
				}
				return
			}
			if c.Place != before.Place || c.State != before.State || c.StepWait != before.StepWait || c.Counts.Pass != before.Counts.Pass {
				t.Fatalf("C, whose passed head the base holds, after the rejection = place %+v (was %+v), state %s (was %s), waits %q (was %q), "+
					"pass %d (was %d); want it as it was", c.Place, before.Place, c.State, before.State, c.StepWait, before.StepWait,
					c.Counts.Pass, before.Counts.Pass)
			}
			if len(told) != 1 || !strings.Contains(told[0], "task c's pull request at head "+pr.HeadSHA) ||
				!strings.Contains(told[0], "Complete this step with its failure, naming those tasks: Legion records a defect") {
				t.Fatalf("C's reviewer was told %q; want once, in the core's words, that the failure of task c's pull request at head %s "+
					"is main's and the step completes with its failure", told, pr.HeadSHA)
			}
		})
	}
}

// On a plan that does not attest, the default task passed at its pull request's head, which stays
// open, and the base of its branch holds that head: its work is already on main (R7). The review
// App requests changes on its round. The rejection returns nothing, as it does for a task whose own
// pull request merged on any plan (#11144, the core's settleRound and rejectedAttestation, which
// read onMain both ways): the issue stays in reviewing, no move back is counted, and the reviewer
// is told once that the failure is main's. The control has no answer of the read of the base: the
// request sends the work back to implementing and tells nothing.
//
// The fault it catches is settleReview's guard reading the own merge alone on a plan that does not
// attest, which sends work a person merged outside Legion's merge back.
func TestARejectionOfATaskWhosePassedHeadTheBaseHoldsReturnsNothingOnAPlanThatDoesNotAttest(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "its passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := workBackEngine()
			seedWorkBackIssue(t, pool, headOne)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				generation, task, err := countedTask(ctx, tx, "LEGION-208")
				if err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, "LEGION-208", generation, task, headOne); err != nil || !onBase {
					return err
				}
				wrote, err := recordHeldOnBase(ctx, tx, records, "LEGION-208", generation, task, headOne)
				if err == nil && !wrote {
					t.Fatalf("the base ancestry of %s at %s was not recorded", task, headOne)
				}
				return err
			})
			reviewerRequestsChanges(t, pool, engine, "1", headOne)
			var told []string
			for _, message := range attestationMessages(t, pool, "LEGION-208") {
				if strings.Contains(message.Body, "the failure is main's") {
					told = append(told, message.Body)
				}
			}
			got, moves := issuePhase(t, pool), backwardMoves(t, pool)
			if !onBase {
				if got != phase.Implementing || moves["reviewing-implementing"] != 1 || len(told) != 0 {
					t.Fatalf("with the work not on main, after the request for changes the issue is in %s, moves back %v, told %q; "+
						"want it in implementing, one reviewing-implementing move, nothing told", got, moves, told)
				}
				return
			}
			if got != phase.Reviewing || len(moves) != 0 || len(told) != 1 || !strings.Contains(told[0], "pull request at head "+headOne) {
				t.Fatalf("with the passed head on the base, after the request for changes the issue is in %s, moves back %v, told %q; "+
					"want it in reviewing, no move back, the reviewer told once that the failure at head %s is main's", got, moves, told, headOne)
			}
		})
	}
}
