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
)

// A task a release before stopped comes through migration 20261215174634 back where it stood, and
// recorded in stopped_task_backlogs: LEGION-208's task runs again at its implementer's step, whose
// claim that release's stop suspended (the daemon's own rule). The daemon's first boot of this
// release moves its issue to backlog before the boot's resume (Engine.BacklogStoppedTasks): the
// stop was a person's or an owner's decision, and backlog is its form in this release. So the boot
// starts nothing of the issue; the issue stands paused in backlog (the engine's leave, a person's
// path); Dispatch is asked to show backlog with the reason posted first; the project's controller
// is told once, naming the issue; and the record of the stop is gone, so a second run moves
// nothing.
//
// The control is the same rows booted with no conversion: the boot's resume starts the stopped
// step's claim again, the task's work starting on its own.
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
		seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: key, Project: "LEGION", Title: "a task its owner stopped", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U"}, phase.Implementing)
		seedTreeLifecycle(t, pool, key)
		seedRuleSuspendedOwner(t, pool, project, key, claim.RoleImplementer)
		if _, err := pool.Exec(t.Context(), `insert into stopped_task_backlogs (issue, generation, task)
			select issue, generation, task from plan_tasks where issue = $1`, key); err != nil {
			t.Fatalf("record the stopped task of %s as the migration does: %v", key, err)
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
		boot(t, pool, engine)

		if starts := oneStartRowsOf(t, pool, key, now); len(starts) != 0 {
			t.Fatalf("the start rows of %s after the conversion and the boot = %+v, want none", key, starts)
		}
		if issue := storedIssue(t, pool, key); issue.Status != record.BacklogStatus || issue.Backlog == nil {
			t.Fatalf("%s after the conversion stands at %q with the pause %+v, want backlog and paused", key, issue.Status, issue.Backlog)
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
		if left := outboxStrings(t, pool, `select issue from stopped_task_backlogs where issue = $1`, key); len(left) != 0 {
			t.Fatalf("stopped_task_backlogs after the conversion holds %q, want nothing of %s", left, key)
		}
		if moved := convert(t, pool, engine); len(moved) != 0 {
			t.Fatalf("a second conversion moved %q, want nothing", moved)
		}
	})
}
