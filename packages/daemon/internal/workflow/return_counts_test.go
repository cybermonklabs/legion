package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func countedClaim(t *testing.T, key string) claim.Token {
	t.Helper()
	return wakeTokenOf(t, key, claim.RoleImplementer)
}

var countedReturns = record.ReturnCounts{Pass: 5,
	BackwardMoves: map[string]int{"reviewing-implementing": 3, "testing-implementing": 2}}

func testsFail(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, times int) {
	t.Helper()
	for range times {
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{})
	}
}

func reviewsReject(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, times int) {
	t.Helper()
	for range times {
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerReviewRejected, record.TaskPlace{}, record.PhaseRow{})
	}
}

func implementerCounts(t *testing.T, pool *pgxpool.Pool, key string) record.ReturnCounts {
	t.Helper()
	row := rowNowOf(t, pool, key, claim.RoleImplementer)
	return record.ReturnCounts{Pass: row.Pass, BackwardMoves: row.BackwardMoves}
}

func sameReturnCounts(got, want record.ReturnCounts) bool {
	if len(got.BackwardMoves) == 0 && len(want.BackwardMoves) == 0 {
		got.BackwardMoves, want.BackwardMoves = nil, nil
	}
	return reflect.DeepEqual(got, want)
}

func implementerView(t *testing.T, pool *pgxpool.Pool, key string) api.PhaseView {
	t.Helper()
	var state api.State
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		state, err = projection.Project(t.Context(), projection.Inputs{Tx: tx, Store: record.NewStore(), Project: "LEGION", Claims: []supervise.Claim{
			{Token: countedClaim(t, key), Issue: key, Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_implementer"},
		}, Now: stepClock})
		return err
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	return state.Issues[key].Workers[claim.RoleImplementer]
}

// If this test fails because it is brittle, delete it.
// An issue with plan rows counts each return on its task: the pass, the rounds, the cap
// told and each move back under its pair live on the task's plan_tasks row, where the walk keeps
// where the task stands, and the implementer's phases row counts nothing. Three reviews that
// request changes and two failed tests on the plan `implementer tester reviewer` count five
// passes and three rounds there, and the cap of 3 is told once. The served state's implementer
// view shows the task's counts.
func TestAnIssueWithPlanRowsCountsOnItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: countedClaim(t, root.Key)})
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	testsFail(t, pool, engine, root.Key, 2)
	reviewsReject(t, pool, engine, root.Key, 3)

	var counts record.ReturnCounts
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		counts, err = engine.store.ReturnCounts(ctx, tx, root.Key, root.Generation, "a")
		return err
	})

	if !sameReturnCounts(counts, countedReturns) {
		t.Fatalf("the task of %s counts %+v, want %+v", root.Key, counts, countedReturns)
	}
	if got := implementerCounts(t, pool, root.Key); !sameReturnCounts(got, record.ReturnCounts{}) {
		t.Fatalf("the implementer's phases row of %s counts %+v, want nothing: an issue with plan rows counts on its task", root.Key, got)
	}
	if view := implementerView(t, pool, root.Key); view.Pass != 5 || !reflect.DeepEqual(view.BackwardMoves, countedReturns.BackwardMoves) {
		t.Fatalf("the served implementer view of %s counts pass %d, moves %v; want the task's 5 and %v", root.Key, view.Pass, view.BackwardMoves, countedReturns.BackwardMoves)
	}
}
