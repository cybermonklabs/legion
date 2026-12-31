package admit

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// stepPlan is a step-based plan: its task names no role, so the parent's plan keeps its child wait.
var stepPlan = []dispatch.WorkflowTask{{ID: "work"}}

// planParent seeds the parent LEGION-1 with seed and, when open is true, one open child. Each Dispatch
// read of an issue answers a plan of tasks at revision 7, or fails with readErr when it is set.
func planParent(t *testing.T, seed func(*testing.T, *pgxpool.Pool), open bool, tasks []dispatch.WorkflowTask,
	readErr *error,
) (*pgxpool.Pool, *Admission) {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seed(t, pool)
	if open {
		seedMirrorChild(t, pool, cfFirst, "in_progress", cfRoot)
	}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if readErr != nil && *readErr != nil {
			return dispatch.WorkflowSnapshot{}, *readErr
		}
		return dispatch.WorkflowSnapshot{
			Issue: key, Project: testProject, Revision: 7, Status: "in_progress", Open: true, Labeled: true,
			Plan:      &dispatch.WorkflowPlan{ID: "positional", Source: "owner", Tasks: tasks},
			Admission: dispatch.WorkflowAdmission{Eligible: true},
		}, nil
	}, func(string) {})
	seedRewritten(t, pool)
	return pool, admission
}

// admittedParent seeds LEGION-1 slotted in admitted, its design approved, recorded at Dispatch sequence
// lastSeq.
func admittedParent(lastSeq int64) func(*testing.T, *pgxpool.Pool) {
	return func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		seedSlottedInPhase(t, pool, testProject, cfRoot, "A", phase.Admitted, func(issue *record.Issue) {
			issue.LastDispatchSeq = lastSeq
		})
		approved := 1
		seedGate(t, pool, record.DesignGate{Issue: cfRoot, ArtifactID: "parent-spec", LatestVersion: 1,
			ApprovedVersion: &approved, EverOpened: true})
	}
}

// startedParent seeds LEGION-1 slotted mid-implementing, with an open pull request and the implementer's
// standing entry, so a pass that settles its child wait stops that phase.
func startedParent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedStarted(t, pool, cfRoot, phase.Implementing, nil)
	seedPullRequest(t, pool, cfRoot, 42, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: cfRoot, Role: claim.RoleImplementer, Claim: "implementer"}, 3,
		"Continue LEGION-1. Issue: LEGION-1. Phase: implementing.", fixedNow.Add(-time.Hour))
}

// stepPlanParent seeds a slotted admitted parent whose Dispatch workflow is a step-based plan, with one
// open child when open is true. The parent's reading answers the plan, or fails with readErr when it is set.
func stepPlanParent(t *testing.T, open bool, readErr *error) (*pgxpool.Pool, *Admission) {
	t.Helper()
	return planParent(t, admittedParent(0), open, stepPlan, readErr)
}

// recoverIn applies the listing recovery inside the admission transaction, as the daemon applies each
// admission fact, with the Dispatch readings ctx holds.
func recoverIn(t *testing.T, ctx context.Context, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.TransactAdmission(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		_, err := admission.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatalf("apply the listing recovery: %v", err)
	}
}

// recoverUnread applies the listing recovery as the daemon does when its listing names no candidate:
// the pass holds no Dispatch reading of the parent.
func recoverUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	recoverIn(t, t.Context(), pool, admission)
}

// rankRead answers the boot's rank ask through intake.ApplyFact, with the Dispatch readings ctx holds.
// intake.ApplyFact runs outside the admission transaction, as the daemon applies ControllerTick,
// DaemonBooted and the Dispatch event facts; the daemon's delivery-rank fact itself runs inside it.
func rankRead(t *testing.T, ctx context.Context, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	ask, ok := admission.TakeRankAsk()
	if !ok {
		t.Fatal("the boot's pass asked for no rank, so no rank answer can run its pass")
	}
	answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "delivery-rank", fmt.Sprintf("rank-%d", ask.ID),
		intake.RankDecisionRead{Ask: ask, Answer: &answer}, admission); err != nil {
		t.Fatalf("apply the rank answer: %v", err)
	}
}

// rankReadUnread answers the boot's rank ask with no Dispatch reading of the parent, as the daemon's
// delivery-rank fact holds none. A pass with no reading drops the wait in either transaction.
func rankReadUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	rankRead(t, t.Context(), pool, admission)
}

// taskWaitUnread applies the task-wait pass as the daemon does after a task snapshot: inside the
// admission transaction, with no Dispatch reading of the parent.
func taskWaitUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.TransactAdmission(t.Context(), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		return admission.ReconcileTaskWait(ctx, tx, TaskWaitFacts{Issue: rewritten, WaitingOn: "a person"})
	}); err != nil {
		t.Fatalf("apply the task wait pass: %v", err)
	}
}

// owedPassReading applies the owed pass through intake.ApplyFact, outside the admission transaction,
// holding Dispatch's workflow reading of each of keys. owedPassAsTheDaemon follows the daemon's order.
func owedPassReading(t *testing.T, pool *pgxpool.Pool, admission *Admission, keys ...string) {
	t.Helper()
	_, _, last := admission.OwedPasses()
	ctx := admission.ReadTaskAdmission(t.Context(), keys)
	id := fmt.Sprintf("owed-pass:%s:test:%d", admission.project, owedPassDelivery.Add(1))
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "owed-pass", id, intake.OwedPass{Since: last.Began}, admission); err != nil {
		t.Fatalf("apply the owed pass %s: %v", id, err)
	}
}

// owedPassAsTheDaemon applies the owed pass in the daemon's order (daemon/owed_pass.go,
// applyOwedAdmissionPass): it reads Dispatch's workflow of keys, asks RetainedWork whether retained
// trees need settling, settles them with ReconcileRetainedTrees in their own transaction when they do,
// and then applies the owed pass inside the admission transaction. It returns RetainedWork's answer.
func owedPassAsTheDaemon(t *testing.T, pool *pgxpool.Pool, admission *Admission, keys ...string) RetainedAdmissionWork {
	t.Helper()
	_, _, last := admission.OwedPasses()
	ctx := admission.ReadTaskAdmission(t.Context(), keys)
	work, err := store.ReadOnly(ctx, testpg.ForProject(pool), "read retained tree work for admission", admission.RetainedWork)
	if err != nil {
		t.Fatalf("read the retained tree work: %v", err)
	}
	if work.Settle {
		if err := store.TransactScoped(ctx, testpg.ForProject(pool), "settle retained tree work for admission", treelock.Exclusive(),
			admission.ReconcileRetainedTrees); err != nil {
			t.Fatalf("settle the retained trees: %v", err)
		}
		ctx = admission.ReadTaskAdmission(t.Context(), keys)
	}
	if err := store.TransactAdmission(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		_, err := admission.Apply(ctx, tx, intake.OwedPass{Since: last.Began})
		return err
	}); err != nil {
		t.Fatalf("apply the owed pass: %v", err)
	}
	return work
}

// bootWithDebt runs the boot's own reconcile, which asks for the rank, answers the rank when answered
// is true, and then owes a pass the way a fact that writes outside a pass does. It returns the owed
// and paid counts after the debt.
func bootWithDebt(t *testing.T, pool *pgxpool.Pool, admission *Admission, answered bool) (owed, paid uint64) {
	t.Helper()
	rankBoot(t, pool, admission)
	if answered {
		drainRank(t, pool, admission)
	}
	oweOnePass(t, pool, admission)
	owed, paid = owedCounts(admission)
	if owed <= paid {
		t.Fatalf("the fixture owes no pass: owed %d, paid %d", owed, paid)
	}
	return owed, paid
}

func TestAPassWithoutAReadingOfAWaitingParentLeavesItsDebtToTheOwedPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		answered bool
		pay      func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{name: "admit.Recover", answered: true, pay: recoverUnread},
		{name: "intake.RankDecisionRead", pay: rankReadUnread},
		{name: "admit.ReconcileTaskWait", answered: true, pay: taskWaitUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := stepPlanParent(t, true, nil)
			owed, paid := bootWithDebt(t, pool, admission, tc.answered)

			tc.pay(t, pool, admission)
			assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
			if gotOwed, gotPaid := owedCounts(admission); gotOwed != owed || gotPaid != paid {
				t.Fatalf("%s with no reading of %s left owed %d and paid %d, want %d and %d: it paid the debt "+
					"without judging the parent's child wait, so no owed pass reads the parent and judges it",
					tc.name, cfRoot, gotOwed, gotPaid, owed, paid)
			}

			owedPassReading(t, pool, admission, cfRoot)
			assertSlots(t, pool, nil)
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
				t.Fatalf("the owed pass read the step-based plan of %s and left its child wait unjudged: %+v", cfRoot, got)
			}
			if gotOwed, gotPaid := owedCounts(admission); gotPaid != gotOwed {
				t.Fatalf("after the owed pass judged the wait, owed %d and paid %d, want them equal", gotOwed, gotPaid)
			}
		})
	}
}

func TestAPassWithAStaleReadingOfAWaitingParentLeavesItsDebtAndACurrentReadingPaysIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lastSeq int64
		keeps   bool
	}{
		{name: "a stale reading", lastSeq: 9, keeps: true},
		{name: "a current reading", lastSeq: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := planParent(t, admittedParent(tc.lastSeq), true, stepPlan, nil)
			if got := issue(t, pool, cfRoot); got.LastDispatchSeq != tc.lastSeq {
				t.Fatalf("the fixture recorded %s at sequence %d, want %d", cfRoot, got.LastDispatchSeq, tc.lastSeq)
			}
			owed, paid := bootWithDebt(t, pool, admission, true)

			recoverIn(t, admission.ReadTaskAdmission(t.Context(), []string{cfRoot}), pool, admission)
			gotOwed, gotPaid := owedCounts(admission)
			if tc.keeps {
				if gotPaid != paid {
					t.Fatalf("the recovery with a reading of %s at revision 7, older than its record at %d, left owed %d "+
						"and paid %d, want paid %d: it paid the debt without a current reading of the parent's plan",
						cfRoot, tc.lastSeq, gotOwed, gotPaid, paid)
				}
				assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
				return
			}
			if gotPaid < owed {
				t.Fatalf("the recovery with a current reading of %s left owed %d and paid %d, want paid at least %d: "+
					"it kept the debt for a child wait it judged itself", cfRoot, gotOwed, gotPaid, owed)
			}
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
				t.Fatalf("the recovery with a current reading of the step-based plan of %s left its child wait unjudged: %+v",
					cfRoot, got)
			}
		})
	}
}

func TestAPassWithoutAReadingOfAParentWithNoOpenChildPaysItsDebt(t *testing.T) {
	t.Parallel()
	pool, admission := stepPlanParent(t, false, nil)
	owed, _ := bootWithDebt(t, pool, admission, true)

	recoverUnread(t, pool, admission)

	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
	if gotOwed, gotPaid := owedCounts(admission); gotOwed != owed || gotPaid != owed {
		t.Fatalf("the recovery with no child wait to judge left owed %d and paid %d, want both %d", gotOwed, gotPaid, owed)
	}
}

func TestAPassWithoutAReadingOfAParentThatAlreadyWaitsPaysItsDebt(t *testing.T) {
	t.Parallel()
	pool, admission := planParent(t, func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		spWaiting(t, pool, cfRoot, phase.Implementing, "Continue LEGION-1. Issue: LEGION-1. Phase: implementing.",
			"its children work", nil)
	}, true, stepPlan, nil)
	if got := issue(t, pool, cfRoot); !got.WaitsOnChildren() {
		t.Fatalf("the fixture parent %s waits on no child: %+v", cfRoot, got.ChildrenWait)
	}
	owed, _ := bootWithDebt(t, pool, admission, true)

	recoverUnread(t, pool, admission)
	if gotOwed, gotPaid := owedCounts(admission); gotPaid < owed {
		t.Fatalf("the recovery with no reading of %s, which already waits on its children, left owed %d and paid %d, "+
			"want paid at least %d: it kept the debt though no child wait is left to judge", cfRoot, gotOwed, gotPaid, owed)
	}
}

func TestAPassInsideTheAdmissionTransactionLeavesAStartedParentsChildWaitToTheOwedPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reads []string
	}{
		{name: "admit.Recover with no reading"},
		{name: "admit.Recover with a reading of the step-based plan", reads: []string{cfRoot}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := planParent(t, startedParent, true, stepPlan, nil)
			owed, paid := bootWithDebt(t, pool, admission, true)

			recoverIn(t, admission.ReadTaskAdmission(t.Context(), tc.reads), pool, admission)
			if got := issue(t, pool, cfRoot); got.WaitsOnChildren() {
				t.Fatalf("the fixture's recovery inside the admission transaction settled the wait of %s: %+v",
					cfRoot, got.ChildrenWait)
			}
			if gotOwed, gotPaid := owedCounts(admission); gotPaid != paid {
				t.Fatalf("%s left owed %d and paid %d (owed %d before), want paid %d: it paid the debt and left the "+
					"started parent %s's child wait unsettled, so no owed pass settles it", tc.name, gotOwed, gotPaid, owed,
					paid, cfRoot)
			}

			if work := owedPassAsTheDaemon(t, pool, admission, cfRoot, cfFirst, rewritten); !work.Settle {
				t.Fatalf("the owed pass found no retained tree to settle for the started parent %s: %+v", cfRoot, work)
			}
			if got := issue(t, pool, cfRoot); got.Phase != phase.AwaitingChildren || !got.WaitsOnChildren() {
				t.Fatalf("the owed pass, in the daemon's order, read the step-based plan of %s and left it in %s, waiting %+v; "+
					"want awaiting_children", cfRoot, got.Phase, got.ChildrenWait)
			}
			if gotOwed, gotPaid := owedCounts(admission); gotPaid < owed {
				t.Fatalf("after the owed pass settled the wait, owed %d and paid %d, want paid at least %d", gotOwed, gotPaid, owed)
			}
		})
	}
}

func TestAPassThatSettlesAStartedParentsChildWaitItselfPaysItsDebt(t *testing.T) {
	t.Parallel()
	pool, admission := planParent(t, startedParent, true, stepPlan, nil)
	owed, _ := bootWithDebt(t, pool, admission, false)

	rankRead(t, admission.ReadTaskAdmission(t.Context(), []string{cfRoot}), pool, admission)
	if got := issue(t, pool, cfRoot); got.Phase != phase.AwaitingChildren || !got.WaitsOnChildren() {
		t.Fatalf("the rank answer outside the admission transaction read the step-based plan of %s and left it in %s, "+
			"waiting %+v; want awaiting_children", cfRoot, got.Phase, got.ChildrenWait)
	}
	if gotOwed, gotPaid := owedCounts(admission); gotPaid < owed {
		t.Fatalf("the rank answer that settled the wait of %s itself left owed %d and paid %d, want paid at least %d: "+
			"it kept a debt with no child wait left to settle", cfRoot, gotOwed, gotPaid, owed)
	}
}

func TestTheOwedPassPaysItsDebtWhenItCannotReadTheWaitingParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		err   error
		reads []string
	}{
		{name: "Dispatch fails the read", err: errors.New("Dispatch answered 503 Service Unavailable"), reads: []string{cfRoot}},
		{name: "the pass holds no reading"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			readErr := tc.err
			pool, admission := stepPlanParent(t, true, &readErr)
			bootWithDebt(t, pool, admission, true)
			recoverUnread(t, pool, admission)
			owed, paid := owedCounts(admission)
			if owed <= paid {
				t.Fatalf("the recovery with no reading of %s paid the debt (owed %d, paid %d), so no owed pass runs", cfRoot, owed, paid)
			}

			owedPassReading(t, pool, admission, tc.reads...)
			if gotOwed, gotPaid := owedCounts(admission); gotOwed != owed || gotPaid != owed {
				t.Fatalf("the owed pass that could not read %s left owed %d and paid %d, want both %d: "+
					"it must pay what it saw and owe no further pass", cfRoot, gotOwed, gotPaid, owed)
			}
			assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "controller", "tick-after-the-owed-pass",
				intake.ControllerTick{}, admission); err != nil {
				t.Fatalf("apply the tick: %v", err)
			}
			if gotOwed, gotPaid := owedCounts(admission); gotOwed != owed || gotPaid != owed {
				t.Fatalf("the tick after the owed pass left owed %d and paid %d, want both %d: no pass is owed again",
					gotOwed, gotPaid, owed)
			}
		})
	}
}
