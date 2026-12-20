package workflow

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The stop of a task at a step whose role the deployment no longer defines tells the controller,
// once (design row 3: "Each step whose role or model is gone fails to start with that reason, and
// the controller is told"), in a task-stopped controller notice that names the role and says why
// the task stopped, as its owner's task-stopped notice says. A boot that stops task a at the
// checker's step 2 tells it; a second boot, which finds the task stopped already, and a person's
// todo, which keeps the same stop, tell it nothing more. A task its owner stopped before the role
// was lost is a lost role's stop only from the todo that finds the role gone (keepLostStop), so
// the boot tells the controller nothing of it and that todo tells it once.
//
// The fault it catches is a lost role's stop told to the owner alone (stopLostRole and
// keepLostStop without the controller's notice), under which the controller hears nothing of a
// task the deployment's own change stopped.
func TestALostRolesStopTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	const why = "step 2 names the role checker, which the deployment no longer defines"
	t.Run("a task the boot stops", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := lostChecker()
		root := checkerAtStep2(t, pool)
		seedTreeLifecycle(t, pool, root.Key)

		for boot := int64(1); boot <= 2; boot++ {
			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
			assertControllerToldOfStop(t, pool, root.Key, "task a of LEGION-208 was stopped: "+why)
		}
		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}
		assertControllerToldOfStop(t, pool, root.Key, "task a of LEGION-208 was stopped: "+why)
	})
	t.Run("a task its owner stopped before the role was lost", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := lostChecker()
		root := checkerAtStep2(t, pool)
		if result := applyFacts(t, pool, deploymentEngine())("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		seedTreeLifecycle(t, pool, root.Key)
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
		if told := controllerNoticesOfKind(t, pool, root.Key, "task-stopped"); len(told) != 0 {
			t.Fatalf("the controller's task-stopped notices after the boot = %+v, want none: the owner's stop stands", told)
		}

		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why {
			t.Fatalf("task a after the todo = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
		}
		assertControllerToldOfStop(t, pool, root.Key, "task a of LEGION-208 was stopped: "+why)
	})
}

// assertControllerToldOfStop fails unless the outbox holds for key exactly one task-stopped
// controller notice, of the checker at step, with the reason said.
func assertControllerToldOfStop(t *testing.T, pool *pgxpool.Pool, key, said string) {
	t.Helper()
	told := controllerNoticesOfKind(t, pool, key, "task-stopped")
	if len(told) != 1 || told[0].Role != deploymentChecker || told[0].Phase != phase.Step || told[0].Reason != said {
		t.Fatalf("the controller's task-stopped notices of %s = %+v, want exactly one of the checker at step saying %q", key, told, said)
	}
}

// controllerNoticesOfKind is every controller notice of that kind the outbox holds for key, in order.
func controllerNoticesOfKind(t *testing.T, pool *pgxpool.Pool, key string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	var notices []record.Notice
	for _, payload := range outboxStrings(t, pool, `select payload::text from outbox where kind = 'controller_notice' and issue = $1
		and payload->>'kind' = '`+string(kind)+`' order by id`, key) {
		var notice record.Notice
		if err := json.Unmarshal([]byte(payload), &notice); err != nil {
			t.Fatalf("decode a controller notice of %s: %v", key, err)
		}
		notices = append(notices, notice)
	}
	return notices
}
