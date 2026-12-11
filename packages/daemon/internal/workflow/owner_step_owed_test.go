package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnOwnersStepNoTurnHeardIsToldAgainByThePeriodicPass(t *testing.T) {
	t.Parallel()
	started := func(t *testing.T) (*pgxpool.Pool, record.Notice) {
		t.Helper()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
		move(t, pool, returnEngine(), root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 1 {
			t.Fatalf("first owner-step = %+v", told)
		}
		dropNotices(t, pool, root.Key)
		seedIdleOwner(t, pool, root.Key, root.Key, time.Time{})
		return pool, told[0]
	}
	t.Run("one telling for the open run", func(t *testing.T) {
		t.Parallel()
		pool, first := started(t)
		later := engineAt(stepClock.Add(time.Hour))
		applyOwned(t, pool, later, "owner-silent:1", ownerSilence("LEGION-208", 1))
		told := ownerSteps(t, pool, "LEGION-208")
		if len(told) != 1 || told[0].Role != claim.RoleImplementer || told[0].Phase != phase.Implementing || told[0].Reason != first.Reason || told[0].OwnerStep == nil || *told[0].OwnerStep != *first.OwnerStep {
			t.Fatalf("periodic pass told %+v, want original run %+v", told, first)
		}
		assertNoClaimStarts(t, pool, "LEGION-208")
		if result := applyOwned(t, pool, later, "owner-silent:1", ownerSilence("LEGION-208", 1)); !result.Duplicate {
			t.Fatalf("same silence = %+v", result)
		}
		applyOwned(t, pool, later, "owner-silent:2", ownerSilence("LEGION-208", 1))
		if told := ownerSteps(t, pool, "LEGION-208"); len(told) != 1 {
			t.Fatalf("pending same-run notice did not suppress second telling: %+v", told)
		}
	})
	t.Run("a completed step is not told again", func(t *testing.T) {
		t.Parallel()
		pool, _ := started(t)
		ownerReportsStep1(t, pool, returnEngine(), "LEGION-208")
		dropNotices(t, pool, "LEGION-208")
		applyOwned(t, pool, engineAt(stepClock.Add(time.Hour)), "owner-silent:1", ownerSilence("LEGION-208", 1))
		if told := ownerSteps(t, pool, "LEGION-208"); len(told) != 0 {
			t.Fatalf("completed step was told again: %+v", told)
		}
	})
	t.Run("a start within the bound is not told again", func(t *testing.T) {
		t.Parallel()
		pool, _ := started(t)
		applyOwned(t, pool, engineAt(stepClock.Add(owedBound/2)), "owner-silent:1", ownerSilence("LEGION-208", 1))
		if told := ownerSteps(t, pool, "LEGION-208"); len(told) != 0 {
			t.Fatalf("new run was told within its bound: %+v", told)
		}
	})
}

func TestAnOwnersCatchUpAndAChildsSilenceTellTheOwnersStepAgain(t *testing.T) {
	t.Parallel()
	t.Run("the owner's launch", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
		move(t, pool, returnEngine(), root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		first := ownerSteps(t, pool, root.Key)[0]
		dropNotices(t, pool, root.Key)
		claimReady(t, pool, returnEngine(), root.Key, claim.RoleArchitect, 2)
		if caught := noticesOf(t, pool, root.Key, "catch-up"); len(caught) != 1 {
			t.Fatalf("launch catch-up = %+v", caught)
		}
		if reason := ownerCatchUpReason(t, pool, root.Key); !strings.Contains(reason, "your own step 1 of task a") {
			t.Fatalf("catch-up does not name the owner's step: %s", reason)
		}
		if told := ownerSteps(t, pool, root.Key); len(told) != 1 || told[0].Reason != first.Reason {
			t.Fatalf("ready told %+v, want original task", told)
		}
		// The ready of the next launch, a fact of its own (a ready of launch 2 again is the same
		// event, which the intake answers Duplicate and no handler reads): the owner-step its
		// launch 2 queued is still queued, so the engine tells the step no second time
		// (owedOwnersStep, record.Store.OwnerStepPending).
		claimReady(t, pool, returnEngine(), root.Key, claim.RoleArchitect, 3)
		if told := ownerSteps(t, pool, root.Key); len(told) != 1 {
			t.Fatalf("the next launch's ready, the owner-step still queued, retold %+v", told)
		}
	})
	t.Run("a child's own step", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		child := childAtOwnersStep(t, pool, engine)
		if told := ownerSteps(t, pool, child.Key); len(told) != 1 {
			t.Fatalf("initial child telling = %+v", told)
		}
		dropNotices(t, pool, child.Key)
		seedIdleOwner(t, pool, "LEGION-208", "LEGION-208", time.Time{})
		seedIdleOwner(t, pool, child.Key, "LEGION-208", time.Time{})
		later := engineAt(stepClock.Add(time.Hour))
		applyOwned(t, pool, later, "owner-silent:root", ownerSilence("LEGION-208", 1))
		if told := ownerSteps(t, pool, child.Key); len(told) != 0 {
			t.Fatalf("ancestor silence told child's work: %+v", told)
		}
		applyOwned(t, pool, later, "owner-silent:child", ownerSilence(child.Key, child.Generation))
		if told := ownerSteps(t, pool, child.Key); len(told) != 1 || told[0].Role != claim.RoleImplementer {
			t.Fatalf("child silence told %+v", told)
		}
		if told := ownerSteps(t, pool, "LEGION-208"); len(told) != 0 {
			t.Fatalf("child's work reached ancestor: %+v", told)
		}
	})
}

func ownerCatchUpReason(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var reason string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := context.Background()
		issue, err := record.NewStore().Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		_, reason, err = TreeCatchUp(ctx, tx, record.NewStore(), nil, *issue)
		return err
	})
	return reason
}
