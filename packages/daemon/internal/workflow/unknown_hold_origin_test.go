package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func legacyHeldRoot(t *testing.T, pool *pgxpool.Pool, key string, heldFrom any) {
	t.Helper()
	legacyRoot(t, pool, key, phase.Held, heldFrom, "in_progress")
}

func legacyRoot(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, heldFrom any, status string) {
	t.Helper()
	execSQL(t, pool, `insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values ($1, $1, 'LEGION', $1, $2, $3, 1, $4, 'U', 1, 'sjawhar/legion', 'main',
		'sjawhar/legion')`, key, string(at), heldFrom, status)
	legacyTreeLifecycle(t, pool, key)
}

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
