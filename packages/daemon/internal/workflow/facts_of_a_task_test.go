package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type taskKept struct {
	state  record.TaskState
	place  record.TaskPlace
	counts record.ReturnCounts
	entry  int64
}

func keptOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, task string) taskKept {
	t.Helper()
	row, ok := tasksOf(t, pool, engine, "LEGION-208")[task]
	if !ok {
		t.Fatalf("the plan of LEGION-208 holds no task %s", task)
	}
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		run, _, err = engine.store.LatestRun(t.Context(), tx, "LEGION-208", row.Place.StepPlace(task))
		return err
	})
	return taskKept{state: row.State, place: row.Place, counts: row.Counts, entry: run.Entry.Entry}
}

func TestARetryOfAnAdmittedIssueWithNoPlanRowsIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedAt(t, pool, root, phase.Admitted)
	if stood := planStandingOf(t, pool, engine, root.Key, root.Generation); stood.plan != nil || stood.issue == nil || stood.issue.Phase != phase.Admitted {
		t.Fatalf("%s stands %+v with the plan %+v at generation %d, want it at admitted with no plan rows: the case's own premise",
			root.Key, stood.issue, stood.plan, root.Generation)
	}
	before := standingOf(t, pool, engine, root.Key, false)

	result := applyFacts(t, pool, engine)("retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer,
		Claim: agentClaim(t, root.Key, "implementer")})
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
		t.Fatalf("the retry = %+v, want PHASE_NOT_RESTARTED", result.Refusal)
	}
	if after := standingOf(t, pool, engine, root.Key, false); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused retry changed %s:\n before %+v\n after  %+v", root.Key, before, after)
	}
}
