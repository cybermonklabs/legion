package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestBootRecoversLegacyTaskJoin(t *testing.T) {
	t.Parallel()
	boot := func(t *testing.T, f *attestationFixture, id string, number int64) {
		t.Helper()
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(f.pool), "daemon", id,
			intake.DaemonBooted{Boot: number}, f.engine, admissionStub{}); err != nil {
			t.Fatalf("apply boot %s: %v", id, err)
		}
	}
	t.Run("ready on an idle issue", func(t *testing.T) {
		t.Parallel()
		f, attempt := legacyImplementerStart(t)
		key := f.issue.Key
		assertWaits(t, tasksOf(t, f.pool, f.engine, key), "d", stepPlace(1), record.StepWaitJoin)
		assertNothingStarted(t, f.pool, key, "d", stepPlace(1))
		if rows := joinRowsOf(t, f.pool, key); len(rows) != 0 {
			t.Fatalf("the legacy wait still has a branch preparation row: %v", rows)
		}

		boot(t, f, "boot:LEGION:1", 1)
		if starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "d"); len(starts) != 1 {
			t.Fatalf("boot queued %d starts for the ready legacy task, want one", len(starts))
		}
		assertRecoveredImplementationStart(t, f, attempt)

		boot(t, f, "boot:LEGION:2", 2)
		assertRecoveredImplementationStart(t, f, attempt)
	})
	t.Run("open child still holds the step", func(t *testing.T) {
		t.Parallel()
		f, _ := legacyImplementerStart(t)
		key := f.issue.Key
		mirrorChild(t, f.pool, cwChild, key, "todo", 1)
		wait := cwOwnedWait(t, f.pool, key, "d", phase.Implementing, phase.AwaitingChildren, "in_progress")

		boot(t, f, "boot:LEGION:1", 1)

		if got := issueOf(t, f.pool, f.engine, key).ChildrenWait; !sameOwnedWait(got, &wait) {
			t.Fatalf("boot changed the open child's wait: got %+v, want %+v", got, wait)
		}
		assertWaits(t, tasksOf(t, f.pool, f.engine, key), "d", stepPlace(1), record.StepWaitJoin)
		assertNothingStarted(t, f.pool, key, "d", stepPlace(1))
	})
	t.Run("regressed input still blocks the step", func(t *testing.T) {
		t.Parallel()
		f, attempt := legacyImplementerStart(t)
		ctx, key, gen, records := t.Context(), f.issue.Key, f.issue.Generation, f.engine.store
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, gen, "a"), stepPlace(1), record.TaskRunning)
		})

		boot(t, f, "boot:LEGION:1", 1)

		tasks := tasksOf(t, f.pool, f.engine, key)
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
		if d := tasks["d"]; d.StepWait != record.StepWaitNone || d.JoinAttempt != attempt || d.StartTask != legacyImplementationBrief {
			t.Fatalf("boot did not park the legacy start at attempt %d with its saved brief: %+v", attempt, d)
		}
		assertNothingStarted(t, f.pool, key, "d", stepPlace(1))
	})
}
