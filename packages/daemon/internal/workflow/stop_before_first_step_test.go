package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func assertStoppedBeforeItsFirstStep(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	if issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped, Since: new(engine.now())}) {
		t.Fatalf("%s stands in %s with hold %+v, want held from admitted for its stopped task since the engine's %s", key, issue.Phase, issue.Hold, engine.now())
	}
	if now := planStandingOf(t, pool, engine, key, issue.Generation); now.plan == nil {
		t.Fatalf("%s has no plan rows at generation %d after the stop, want the plan its first step would walk", key, issue.Generation)
	}
	if task := taskOf(t, pool, engine, key); task.State != record.TaskStopped || task.Place != (record.TaskPlace{}) {
		t.Fatalf("the task of %s is %s at %+v, want stopped at no act", key, task.State, task.Place)
	}
}
