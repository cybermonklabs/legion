package admit

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// stepPlanParent seeds a slotted parent whose Dispatch workflow is a step-based plan, with one open
// child when open is true. The parent's reading answers the plan, or fails with readErr when it is set.
func stepPlanParent(t *testing.T, open bool, readErr *error) (*pgxpool.Pool, *Admission) {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedSlotted(t, pool, cfRoot, "A")
	approved := 1
	seedGate(t, pool, record.DesignGate{Issue: cfRoot, ArtifactID: "parent-spec", LatestVersion: 1,
		ApprovedVersion: &approved, EverOpened: true})
	if open {
		seedMirrorChild(t, pool, cfFirst, "in_progress", cfRoot)
	}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if readErr != nil && *readErr != nil {
			return dispatch.WorkflowSnapshot{}, *readErr
		}
		return dispatch.WorkflowSnapshot{
			Issue: key, Project: testProject, Revision: 7, Status: "in_progress", Open: true, Labeled: true,
			Plan:      &dispatch.WorkflowPlan{ID: "positional", Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "work"}}},
			Admission: dispatch.WorkflowAdmission{Eligible: true},
		}, nil
	}, func(string) {})
	seedRewritten(t, pool)
	return pool, admission
}

// recoverUnread applies the listing recovery as the daemon does when its listing names no candidate:
// the pass holds no Dispatch reading of the parent.
func recoverUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.TransactAdmission(t.Context(), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		_, err := admission.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatalf("apply the listing recovery: %v", err)
	}
}

// rankReadUnread answers the boot's rank ask as the daemon's delivery-rank fact does: with no Dispatch
// reading of the parent.
func rankReadUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	ask, ok := admission.TakeRankAsk()
	if !ok {
		t.Fatal("the boot's pass asked for no rank, so no rank answer can run its pass")
	}
	answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "delivery-rank", fmt.Sprintf("rank-%d", ask.ID),
		intake.RankDecisionRead{Ask: ask, Answer: &answer}, admission); err != nil {
		t.Fatalf("apply the rank answer: %v", err)
	}
}

// owedPassReading applies the owed pass as the daemon does: it first reads Dispatch's workflow of
// every live issue.
func owedPassReading(t *testing.T, pool *pgxpool.Pool, admission *Admission, keys ...string) {
	t.Helper()
	_, _, last := admission.OwedPasses()
	ctx := admission.ReadTaskAdmission(t.Context(), keys)
	id := fmt.Sprintf("owed-pass:%s:test:%d", admission.project, owedPassDelivery.Add(1))
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "owed-pass", id, intake.OwedPass{Since: last.Began}, admission); err != nil {
		t.Fatalf("apply the owed pass %s: %v", id, err)
	}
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
