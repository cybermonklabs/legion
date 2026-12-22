package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// legacyHeldRoot writes key as the release before the step runs leaves it, in that release's
// columns: a root of its own at generation 1, held, with heldFrom the phase its hold came from, nil
// for a hold of no phase, with no plan rows and no run, and its tree's lifecycle open. The step
// runs' fill (step_runs_unplanned) gives such an issue its plan of one task, default, held at no
// act.
func legacyHeldRoot(t *testing.T, pool *pgxpool.Pool, key string, heldFrom any) {
	t.Helper()
	legacyRoot(t, pool, key, phase.Held, heldFrom, "in_progress")
}

// legacyRoot records a generation-one root in the release-before columns and opens its lifecycle,
// both as the release before wrote them (legacyTreeLifecycle).
func legacyRoot(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, heldFrom any, status string) {
	t.Helper()
	execSQL(t, pool, `insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values ($1, $1, 'LEGION', $1, $2, $3, 1, $4, 'U', 1, 'sjawhar/legion', 'main',
		'sjawhar/legion')`, key, string(at), heldFrom, status)
	legacyTreeLifecycle(t, pool, key)
}

// An issue the release before held with no phase for its hold (held_from null), or held from
// admitted, stood held with no plan rows. The step-run upgrade gives each its plan of one task held
// at no act, the one of no phase with the origin of its hold unknown (plan_tasks.hold_origin_unknown),
// and the hold migration (store migration 20261222065143_obsolete_holds) that the deploy's migrate
// applies after it releases each into the wait for its first act: its task waits at no act with no
// hold reason and no unknown origin, and the first reconciling write (Engine.WriteIssue) derives
// admitted with no hold, where the design gate, the waiting line and admission start its first
// step. The state route serves each at admitted with no heldFrom. So no reader of this release
// meets a failed claim's hold at no act, of a known origin or of none.
//
// The fault it catches is a hold at no act that the migration leaves held, or releases into a task
// that runs at no act, where no role works. Its control replaces the migration's release of a held
// task below with 'running', under which each released task runs at no act:
//
//	update plan_tasks t set state=case when t.running_kind='' then 'waiting' else 'running' end
func TestTheHoldMigrationReleasesALegacyHoldAtNoAct(t *testing.T) {
	t.Parallel()
	st, pool, pending := storeBeforeTheStepRuns(t)
	const unknown, admitted = "LEGION-321", "LEGION-322"
	legacyHeldRoot(t, pool, unknown, nil)
	legacyHeldRoot(t, pool, admitted, string(phase.Admitted))
	if applied, err := st.Migrate(t.Context()); err != nil || applied != pending {
		t.Fatalf("the deploy's migrate over the release before = %d migrations, %v; want the %d from the step runs on", applied, err, pending)
	}

	engine := stepEngine(nil)
	for _, key := range []string{unknown, admitted} {
		if task := soleTask(t, pool, key); task.State != record.TaskWaiting || task.Place != (record.TaskPlace{}) || task.HoldReason != "" ||
			task.HoldOriginUnknown {
			t.Fatalf("the task of %s after the migrate is %s at %+v for %q, its hold's origin unknown %t; want waiting at no act for its first act with no hold",
				key, task.State, task.Place, task.HoldReason, task.HoldOriginUnknown)
		}
		if written := writtenOver(t, pool, engine, key); written.Phase != phase.Admitted || written.Hold != nil {
			t.Fatalf("%s after the migrate stands in %s with hold %+v, want admitted with none, where its task stands", key, written.Phase, written.Hold)
		}
		if served := servedIssue(t, pool, key); served.Phase != phase.Admitted || served.HeldFrom != "" {
			t.Fatalf("the state serves %s in %s held from %q, want admitted with no heldFrom", key, served.Phase, served.HeldFrom)
		}
	}
}
