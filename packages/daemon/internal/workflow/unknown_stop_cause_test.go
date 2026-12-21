package workflow

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// unknownStopRig is LEGION-208 of version 1 of `implementer checker`, task a stopped by its owner
// at the checker's step 2, with the engine logging into logs. The owner's stop records the cause
// owner with a stop episode of its own.
type unknownStopRig struct {
	pool   *pgxpool.Pool
	engine *Engine
	root   record.Issue
	logs   *bytes.Buffer
	boots  int64
}

func stoppedByItsOwner(t *testing.T) *unknownStopRig {
	t.Helper()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
		ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget, then check it.", "implementer", "checker"))))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))
	seedTreeLifecycle(t, pool, root.Key)
	logs := &bytes.Buffer{}
	engine.log = slog.New(slog.NewTextHandler(logs, nil))
	return &unknownStopRig{pool: pool, engine: engine, root: root, logs: logs}
}

// oldWriterRewrites is a release before the stop cause rewriting task a's stopped reason: its
// write names stopped_reason and no cause, so the store reads the stop as an unknown cause in a
// fresh stop episode.
func (r *unknownStopRig) oldWriterRewrites(t *testing.T, reason string) {
	t.Helper()
	execSQL(t, r.pool, `update plan_tasks set stopped_reason = $2 where issue = $1 and task = 'a'`, r.root.Key, reason)
}

func (r *unknownStopRig) boot(t *testing.T) {
	t.Helper()
	r.boots++
	rebooted(t, r.pool)
	applyRefusingNothing(t, r.pool, r.engine, intake.DaemonBooted{Boot: r.boots})
}

// told is the controller's task-stopped notices of LEGION-208 that report an unknown stop cause.
func (r *unknownStopRig) told(t *testing.T) []record.Notice {
	t.Helper()
	var unknown []record.Notice
	for _, notice := range controllerNoticesOfKind(t, r.pool, r.root.Key, "task-stopped") {
		if strings.Contains(notice.Reason, "unknown stop cause") {
			unknown = append(unknown, notice)
		}
	}
	return unknown
}

func (r *unknownStopRig) assertTold(t *testing.T, when string, notices int) {
	t.Helper()
	told := r.told(t)
	if len(told) != notices {
		t.Fatalf("the controller's unknown-cause notices %s = %+v, want %d", when, told, notices)
	}
	for _, notice := range told {
		if notice.Kind != "task-stopped" || notice.Role != "" || notice.Phase != "" || !strings.Contains(notice.Reason, "task a of LEGION-208") {
			t.Fatalf("the unknown-cause notice %+v, want a task-stopped notice with no role and no phase that names task a of LEGION-208", notice)
		}
	}
	if lines := strings.Count(r.logs.String(), "a task has an unknown stop cause"); lines != notices {
		t.Fatalf("the unknown-cause log lines %s = %d (%q), want %d", when, lines, r.logs.String(), notices)
	}
}

func (r *unknownStopRig) assertStopped(t *testing.T, when string) {
	t.Helper()
	if task := taskOf(t, r.pool, r.engine, r.root.Key); task.State != record.TaskStopped {
		t.Fatalf("task a %s = %s, want stopped: nothing restarts a stop on its own", when, task.State)
	}
}

func (r *unknownStopRig) assertRestarted(t *testing.T, when string) {
	t.Helper()
	if task := taskOf(t, r.pool, r.engine, r.root.Key); task.State == record.TaskStopped {
		t.Fatalf("task a %s is still stopped, want it started again", when)
	}
}

// A stop whose cause is unknown, an old writer's rewrite of its reason, is told to the controller
// once per stop episode, with one log line naming the task, whatever its reason says: a reason
// that reads like the owner's and one that reads like a lost role's are both unknown. A second boot
// tells that episode nothing more, and no boot restarts the task. A person's todo and the owner's
// later version still restart it, and the episode is not told again. A second old rewrite is a
// second episode and is told once. The owner's stop with its cause recorded is the control: no
// unknown-cause notice, and a person's todo restarts it.
//
// The faults it catches are an unknown stop told to nobody, told at every boot, read from its
// reason text, or restarted by a boot; and an explicit restart refused.
func TestAnUnknownStopCauseIsToldOncePerEpisodeAndNeverRestartsOnItsOwn(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		"task a of LEGION-208 was stopped by its owner",
		"step 2 names the role checker, which the deployment no longer defines",
	} {
		t.Run("a person's todo after an old rewrite: "+reason, func(t *testing.T) {
			t.Parallel()
			r := stoppedByItsOwner(t)
			r.oldWriterRewrites(t, reason)
			r.boot(t)
			r.assertTold(t, "after the first boot", 1)
			r.boot(t)
			r.assertTold(t, "after the second boot", 1)
			r.assertStopped(t, "after two boots")
			mustTake(t, "the person's todo", applyFacts(t, r.pool, r.engine)("todo", personsTodo(r.root.Key)))
			r.assertRestarted(t, "after the person's todo")
			r.assertTold(t, "after the person's todo", 1)
		})
	}
	t.Run("the owner's later version after an old rewrite", func(t *testing.T) {
		t.Parallel()
		r := stoppedByItsOwner(t)
		r.oldWriterRewrites(t, "an old release rewrote this stop")
		mustTake(t, "version 2", applyFacts(t, r.pool, r.engine)(planID(r.root.Key, r.root.Generation, 2),
			ownersPlan(t, r.root.Key, r.root.Generation, 2, givenTask(t, "Build the widget, then check it twice.", "implementer", "checker"))))
		r.assertRestarted(t, "after version 2")
		r.assertTold(t, "after version 2, which ended the unknown stop", 1)
		r.boot(t)
		r.assertTold(t, "after a boot", 1)
	})
	t.Run("two old rewrites are two episodes", func(t *testing.T) {
		t.Parallel()
		r := stoppedByItsOwner(t)
		r.oldWriterRewrites(t, "the first old rewrite")
		r.boot(t)
		r.assertTold(t, "after the first episode's boot", 1)
		r.oldWriterRewrites(t, "the second old rewrite")
		r.boot(t)
		r.assertTold(t, "after the second episode's boot", 2)
		r.boot(t)
		r.assertTold(t, "after a third boot", 2)
		r.assertStopped(t, "after three boots")
	})
	t.Run("the control: the owner's recorded stop", func(t *testing.T) {
		t.Parallel()
		r := stoppedByItsOwner(t)
		r.boot(t)
		r.boot(t)
		r.assertTold(t, "after two boots", 0)
		r.assertStopped(t, "after two boots")
		mustTake(t, "the person's todo", applyFacts(t, r.pool, r.engine)("todo", personsTodo(r.root.Key)))
		r.assertRestarted(t, "after the person's todo")
	})
	// The boot converts a legacy merge row of an issue in the workflow (convertLegacyMerges) before
	// it tells the unknown stops, so the row told here is one it leaves held: its issue's park.
	t.Run("a legacy merge row held for its children that the boot leaves held", func(t *testing.T) {
		t.Parallel()
		r := stoppedByItsOwner(t)
		execSQL(t, r.pool, `update plan_tasks set state = 'held', hold_reason = 'children', running_kind = 'merge', position = 0, stopped_reason = ''
			where issue = $1 and task = 'a'`, r.root.Key)
		execSQL(t, r.pool, `update issues set status = 'backlog' where key = $1`, r.root.Key)
		r.boot(t)
		r.boot(t)
		r.assertTold(t, "after two boots", 1)
	})
}
