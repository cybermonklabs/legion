package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// A task a release before stopped comes through migration 20261215174634 back where it stood, and
// recorded in stopped_task_backlogs. The rows are the migration's: the database is taken back below
// it (its way back), LEGION-208 is written as an upgraded v28 database holds an issue whose running
// task its owner stopped at the implementer's step, and the migration runs over it. That issue had
// stood in a phase of its own, so it carries TakenBack (record.Issue.TakenBack, written by the
// workflow's transition). It keeps its admission slot: v28 kept the slot of a task stopped at a
// step ("A task stopped at a step keeps that step's slot and stands in the active set",
// record.HeldTaskStopped at main's record/held.go), and no migration since deletes a slot. Its
// implementer's claim is suspended by the daemon's own rule, as the stop's step_stop left it; 20261214120600
// already took away its task-stopped hold. After the migration its task runs again at step 1 and
// is recorded.
//
// The daemon's first boot of this release moves the issue to backlog before the boot's resume
// (Engine.BacklogStoppedTasks): the stop was a person's or an owner's decision, and backlog is its
// form in this release. So the boot starts nothing of the issue; the issue stands paused in backlog
// (the engine's leave, a person's path); Dispatch is asked to show backlog with the reason posted
// first; the project's controller is told once, naming the issue; and the record of the stop is
// gone, so a second run moves nothing.
//
// The control is the same migrated rows booted with no conversion: the boot's resume starts the
// stopped step's claim again, the task's work starting on its own.
func TestTheFirstBootMovesAnIssueWhoseTaskAReleaseBeforeStoppedToBacklog(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	seed := func(t *testing.T) (*pgxpool.Pool, *Engine, time.Time) {
		t.Helper()
		pool := migratedPool(t)
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			t.Fatal(err)
		}
		up, back := stoppedTaskRemovedMigration(t)
		if _, err := pool.Exec(t.Context(), back); err != nil {
			t.Fatalf("take the database below migration %d: %v", up.Version, err)
		}
		seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: key, Project: "LEGION", Title: "a task its owner stopped", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", TakenBack: true}, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
		seedRuleSuspendedOwner(t, pool, project, key, claim.RoleImplementer)
		if _, err := pool.Exec(t.Context(), `update plan_tasks set state = 'stopped', stopped_reason = 'task a of LEGION-208 was stopped by its owner'
			where issue = $1`, key); err != nil {
			t.Fatalf("stop the task of %s as v28 wrote it: %v", key, err)
		}
		applyMigration(t, pool, up)
		if got := outboxStrings(t, pool, `select task || ' ' || (select state from plan_tasks p where p.issue = b.issue and p.task = b.task)
			from stopped_task_backlogs b where b.issue = $1`, key); len(got) != 1 || !strings.HasSuffix(got[0], " running") {
			t.Fatalf("the premise: the migration recorded %q of %s, want its one task, running again", got, key)
		}
		engine := testEngine(config.DesignGateRootIssues, nil)
		return pool, engine, engine.now()
	}
	boot := func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
		t.Helper()
		if _, err := intake.ApplyFact(t.Context(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
	}
	convert := func(t *testing.T, pool *pgxpool.Pool, engine *Engine) []string {
		t.Helper()
		var moved []string
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			moved, err = engine.BacklogStoppedTasks(ctx, tx)
			return err
		})
		return moved
	}

	t.Run("the boot alone starts the stopped step again", func(t *testing.T) {
		pool, engine, now := seed(t)
		boot(t, pool, engine)
		if starts := oneStartRowsOf(t, pool, key, now); len(starts) != 1 || starts[0].role != claim.RoleImplementer {
			t.Fatalf("the start rows of %s after the boot alone = %+v, want the implementer's: the task would start on its own", key, starts)
		}
	})

	t.Run("the conversion before the boot moves the issue to backlog", func(t *testing.T) {
		pool, engine, now := seed(t)
		if moved := convert(t, pool, engine); !reflect.DeepEqual(moved, []string{key}) {
			t.Fatalf("the conversion moved %q, want %s", moved, key)
		}
		paused := storedIssue(t, pool, key)
		if paused.Backlog == nil {
			t.Fatalf("%s after the conversion stands at %q with no pause, want paused for backlog", key, paused.Status)
		}
		boot(t, pool, engine)

		if starts := oneStartRowsOf(t, pool, key, now); len(starts) != 0 {
			t.Fatalf("the start rows of %s after the conversion and the boot = %+v, want none", key, starts)
		}
		writes := outboxStrings(t, pool, `select payload->>'status' || ' ' || (payload->>'observedStatus') || ' ' || (payload->>'reason') from outbox
			where kind = 'dispatch_status' and issue = $1 order by id`, key)
		if len(writes) != 1 || !strings.HasPrefix(writes[0], "backlog in_progress ") || !strings.Contains(writes[0], "stopped") {
			t.Fatalf("the Dispatch status writes of %s = %q, want one to backlog over in_progress whose reason names the stop", key, writes)
		}
		told := outboxStrings(t, pool, `select payload->>'reason' from outbox where kind = 'controller_notice' and issue = $1 order by id`, key)
		if len(told) != 1 || !strings.Contains(told[0], key) || !strings.Contains(told[0], "backlog") {
			t.Fatalf("the controller notices of %s = %q, want one naming it and its move to backlog", key, told)
		}
		// Dispatch's event of the status write lands after the boot, as the daemon's own act. The
		// engine keeps the pause the conversion made (admission, a stub here, records the status).
		echo := intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: record.BacklogStatus,
			Title: "a task its owner stopped", Rank: "U", DaemonActor: true}
		if result := applyFacts(t, pool, engine)("backlog-echo", echo); result.Refusal != nil {
			t.Fatalf("Dispatch's event of the backlog was refused: %+v", result.Refusal)
		}
		if issue := storedIssue(t, pool, key); issue.Backlog == nil || !issue.Backlog.At.Equal(paused.Backlog.At) || issue.Backlog.SavedAt != nil {
			t.Fatalf("%s after Dispatch's event holds the pause %+v, want the conversion's pause %+v kept", key, issue.Backlog, paused.Backlog)
		}
		if starts := oneStartRowsOf(t, pool, key, now); len(starts) != 0 {
			t.Fatalf("the start rows of %s after Dispatch's event = %+v, want none", key, starts)
		}
		if saves := outboxStrings(t, pool, `select id::text from outbox where kind = 'issue_bundle' and issue = $1 and (payload->>'save')::boolean`, key); len(saves) != 1 {
			t.Fatalf("the saves queued for %s after Dispatch's event = %q, want the conversion's one: the event pauses it no second time", key, saves)
		}
		if left := outboxStrings(t, pool, `select issue from stopped_task_backlogs where issue = $1`, key); len(left) != 0 {
			t.Fatalf("stopped_task_backlogs after the conversion holds %q, want nothing of %s", left, key)
		}
		if moved := convert(t, pool, engine); len(moved) != 0 {
			t.Fatalf("a second conversion moved %q, want nothing", moved)
		}
	})

	// The conversion's save fails, as it does while the pod holds unpushed work, and a person moves
	// the issue to todo, as the save's failure notice asks: the pause ends before its save, and its
	// stopped step, whose claim the daemon's rule still holds suspended, starts again where it
	// stands, as the conversion's reason tells the person. The daemon applies each Dispatch event
	// through the engine and then admission (admit/handlers.go), which records the event's status
	// (admit's recordObservation): when the todo reaches the engine, the record still shows the
	// backlog of Dispatch's event, so the owners are read with the issue as the todo leaves it. The
	// stub here records nothing, so the test writes the backlog event's observation as admission
	// would. Its control: the owners read from the record as it stands at the todo, the issue out of
	// the workflow at backlog, under which no start is queued and the task stands running with no
	// worker until the next boot.
	t.Run("a todo after a failed save starts the stopped step again", func(t *testing.T) {
		pool, engine, now := seed(t)
		if moved := convert(t, pool, engine); !reflect.DeepEqual(moved, []string{key}) {
			t.Fatalf("the conversion moved %q, want %s", moved, key)
		}
		boot(t, pool, engine)
		apply := applyFacts(t, pool, engine)
		echo := intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: record.BacklogStatus,
			Title: "a task its owner stopped", Rank: "U", DaemonActor: true}
		if result := apply("backlog-echo", echo); result.Refusal != nil {
			t.Fatalf("Dispatch's event of the backlog was refused: %+v", result.Refusal)
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			store := record.NewStore()
			observed, err := store.Issue(t.Context(), tx, key)
			if err != nil || observed == nil {
				t.Fatalf("read %s after Dispatch's event of the backlog: %+v, %v", key, observed, err)
			}
			observed.Status, observed.DispatchStatus, observed.LastDispatchSeq = record.BacklogStatus, record.BacklogStatus, echo.Seq
			return recordtest.WriteIssue(t.Context(), tx, store, *observed)
		})
		if result := apply("save-failed", intake.BacklogSaveFailed{Issue: key, Generation: 1, Failure: "the working copy holds unpushed work"}); result.Refusal != nil {
			t.Fatalf("the failed save was refused: %+v", result.Refusal)
		}
		if issue := storedIssue(t, pool, key); !issue.SavingForBacklog() || issue.Status != record.BacklogStatus {
			t.Fatalf("the premise: %s after the failed save holds the pause %+v at status %q, want one still saving at backlog", key, issue.Backlog, issue.Status)
		}
		todo := intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 3, Type: "issue.updated", Status: "todo",
			Title: "a task its owner stopped", Rank: "U"}
		if result := apply("todo", todo); result.Refusal != nil {
			t.Fatalf("the person's todo was refused: %+v", result.Refusal)
		}
		if issue := storedIssue(t, pool, key); issue.Backlog != nil {
			t.Fatalf("%s after the todo holds the pause %+v, want it ended", key, issue.Backlog)
		}
		if starts := oneStartRowsOf(t, pool, key, now); len(starts) != 1 || starts[0].role != claim.RoleImplementer {
			t.Fatalf("the start rows of %s after the todo = %+v, want the implementer's: its stopped step starts again", key, starts)
		}
	})
}

// stoppedTaskRemovedMigration is migration 20261215174634, which clears the stopped state and records
// each stopped task, and the way back its header carries.
func stoppedTaskRemovedMigration(t *testing.T) (migrations.Migration, string) {
	t.Helper()
	const version = 20261215174634
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	back, err := migrations.WayBack(version)
	if err != nil {
		t.Fatalf("the way back of %d: %v", version, err)
	}
	for _, m := range all {
		if m.Version == version {
			return m, back
		}
	}
	t.Fatalf("no embedded migration %d", version)
	return migrations.Migration{}, ""
}

// applyMigration runs m over pool and records its version, as the store's migrate does.
func applyMigration(t *testing.T, pool *pgxpool.Pool, m migrations.Migration) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), m.SQL); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), "insert into schema_version (version) values ($1::bigint)", m.Version)
		return err
	}); err != nil {
		t.Fatalf("apply migration %s: %v", m.Name, err)
	}
}
