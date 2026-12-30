package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

func TestAnOrdinaryRetainedFactLeavesAStagedJoinToDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		prior bool
	}{
		{name: "matching generation"},
		{name: "prior generation", prior: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, attempt := legacyImplementerStart(t)
			key, generation := f.issue.Key, f.issue.Generation
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
					values ($1, $2, '653ca382-1715-4751-a141-c400559de0be', $3,
						jsonb_build_array(
							jsonb_build_object('id', 'a', 'legacy_task', 'a', 'legacy_place', 1, 'generation', $3::bigint,
								'role', 'implementer', 'type', 'implementation', 'needs', '[]'::jsonb, 'attests', '[]'::jsonb),
							jsonb_build_object('id', 'd', 'legacy_task', 'd', 'legacy_place', 1, 'generation', $3::bigint,
								'role', 'implementer', 'type', 'implementation', 'needs', '["a"]'::jsonb, 'attests', '[]'::jsonb)),
						'{}'::jsonb)`, key, f.issue.Project, generation)
				return err
			})
			if tc.prior {
				readmitLegacyStart(t, f)
			}
			assertWaits(t, tasksOf(t, f.pool, f.engine, key), "d", stepPlace(1), record.StepWaitJoin)
			assertNothingStarted(t, f.pool, key, "d", stepPlace(1))

			factTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := f.engine.store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				return f.engine.WriteIssue(ctx, tx, *issue)
			})

			if tc.prior {
				assertRecoveredImplementationStart(t, f, attempt)
				return
			}
			assertNothingStarted(t, f.pool, key, "d", stepPlace(1))
			assertWaits(t, tasksOf(t, f.pool, f.engine, key), "d", stepPlace(1), record.StepWaitJoin)
		})
	}
}
