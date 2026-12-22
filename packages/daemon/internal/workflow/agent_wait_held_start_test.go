package workflow

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// legacyWaitConversionStamp is the stamp of 20261218200127_legacy_agent_waits, the migration that
// gives each wait for an agent an earlier release wrote the workflow core's held start at the deploy.
// A release that ships no such migration has none at or above it.
const legacyWaitConversionStamp = 20261218200127

// missingHeldStarts names each task of s, the state the workflow core's loader gave for key, that
// runs and waits for its agent with no held start of its own: a waiter of that task at s's
// generation, at the task's place, of an episode other than 0, whose start obligation of that place
// the project's obligation table holds open at that generation. The open obligations are read from
// the store (core_live_obligations), not through the loader.
func missingHeldStarts(t *testing.T, pool *pgxpool.Pool, key string, s coreworkflow.State) []string {
	t.Helper()
	var missing []string
	for _, task := range s.Tasks {
		if task.State != coreworkflow.TaskRunning || task.Wait != coreworkflow.WaitAgent {
			continue
		}
		i := slices.IndexFunc(s.AgentWaiters, func(w coreworkflow.AgentWaiter) bool {
			return w.Task == task.ID && w.Generation == s.Generation && w.Place == task.At && w.Episode != 0
		})
		if i < 0 {
			missing = append(missing, fmt.Sprintf("%s at %d of generation %d has no waiter of its own among %+v", task.ID, task.At, s.Generation, s.AgentWaiters))
			continue
		}
		w := s.AgentWaiters[i]
		var open int
		if err := pool.QueryRow(t.Context(), `select count(*) from core_live_obligations
			where core = $1 and issue = $2 and generation = $3 and kind = 'start' and subject = $4 and episode = $5`,
			workflowcore.Name, key, s.Generation, fmt.Sprintf("%s/%s/%d/%s/agent-wait", key, task.ID, task.At, w.Role), int64(w.Episode)).Scan(&open); err != nil {
			t.Fatalf("read the open start obligation of %s's wait: %v", task.ID, err)
		}
		if open != 1 {
			missing = append(missing, fmt.Sprintf("%s at %d holds waiter %+v whose start obligation the table holds open %d times", task.ID, task.At, w, open))
		}
	}
	return missing
}

// waitingTasks is the tasks of s that run and wait for their agent.
func waitingTasks(s coreworkflow.State) []string {
	var waiting []string
	for _, task := range s.Tasks {
		if task.State == coreworkflow.TaskRunning && task.Wait == coreworkflow.WaitAgent {
			waiting = append(waiting, task.ID)
		}
	}
	return waiting
}

// poolBeforeTheLegacyWaitConversion is a database of its own as a daemon of the release before the
// conversion of legacy waits left it: every embedded migration stamped below
// legacyWaitConversionStamp, applied as the store applies one (the SQL and its schema_version row in
// one transaction), so 20261217084907_core_agent_wait has marked each wait for an agent 0. It answers
// a pool for the fixtures, with migratedPool's legacy-mode runs, and the store whose Migrate is the
// deploy of this release: it applies what the binary embeds at or above that stamp.
func poolBeforeTheLegacyWaitConversion(t *testing.T) (*pgxpool.Pool, *store.Store) {
	t.Helper()
	ctx := context.Background()
	url := testdb.Database(t, "legion_workflow_deploy")
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("open the store of the release before: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	widened := false
	for _, migration := range all {
		if migration.Version >= legacyWaitConversionStamp {
			break
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	// The release before builds this index while it serves, not in its migrations.
	// Its predicate uses retired; the current builder requires the later over column.
	if _, err := st.Pool().Exec(ctx, `create index claims_architect on claims (tree)
		with (deduplicate_items = off) where role = 'architect' and not retired`); err != nil {
		t.Fatalf("build the release-before claims_architect index: %v", err)
	}
	config, err := pg.PoolConfig(url)
	if err != nil {
		t.Fatalf("configure a pool on the store of the release before: %v", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool on the store of the release before: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "alter table run_retros alter column task_attestations set default false"); err != nil {
		t.Fatalf("start the runs in legacy mode: %v", err)
	}
	return pool, st
}

// A running task that waits for its agent has a held start of its own in the state the workflow
// core's loader gives: a waiter of that task at the issue's generation and at the task's place, of
// an episode other than 0, whose start obligation the project's table holds open (the verification
// ledger's rows HC-4 and PG-K9). It holds after each writer that leaves a task waiting for its agent:
//
//   - the core's busy start: p's start finds k busy, as s does k (coreWait), and p waits on the
//     core's one wait for k;
//   - a re-admission's carry of that run to generation 2 (record.Store.CarryPlan, carried, and the
//     issue written at generation 2, as admit's readmit writes both);
//   - the deploy over a wait the release before wrote: y's step waits for k on its row alone, which
//     20261217084907_core_agent_wait marked 0, while x does k, and the deploy migrates the store
//     (store.Store.Migrate) as the daemon's boot does.
//
// The first and the third load a waiting task, so the check is not empty there. The fault it catches
// is a writer that leaves a step waiting for its agent on no wait of the core's, which the loader then
// gives with episode 0 (a carry that copies step_wait and not its mark, or no migration that
// converts a legacy wait), or skips (its control: the carry's or the migration's conversion taken
// out).
func TestATaskThatWaitsForItsAgentIsLoadedWithItsOwnHeldStart(t *testing.T) {
	t.Parallel()
	busy := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskWaiting},
			keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "s"}, state: record.TaskWaiting})
		coreWait(t, pool, engine, root.Key, "p", stepPlace(1), claim.RoleImplementer)
		return pool, engine, root
	}

	t.Run("the core's busy start", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := busy(t)
		s := committedCoreState(t, pool, engine, root.Key)
		if waiting := waitingTasks(s); !slices.Equal(waiting, []string{"p"}) {
			t.Fatalf("the loaded state's tasks that wait for their agent are %v, want p: the case is not reached", waiting)
		}
		if missing := missingHeldStarts(t, pool, root.Key, s); len(missing) != 0 {
			t.Fatalf("after the core's busy start: %s", strings.Join(missing, "; "))
		}
	})

	t.Run("a re-admission's carry", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := busy(t)
		next := root.Generation + 1
		seedRecord(t, pool, func(tx pgx.Tx) error {
			if err := engine.store.CarryPlan(t.Context(), tx, root.Key, root.Generation, next, true); err != nil {
				return err
			}
			issue, err := engine.store.Issue(t.Context(), tx, root.Key)
			if err != nil {
				return err
			}
			issue.Generation, issue.TreeGeneration, issue.ReadmittedGeneration = next, next, next
			return engine.WriteIssue(t.Context(), tx, *issue)
		})
		s := committedCoreState(t, pool, engine, root.Key)
		if s.Generation != int64(next) {
			t.Fatalf("the loaded state is of generation %d, want %d: the case is not reached", s.Generation, next)
		}
		if missing := missingHeldStarts(t, pool, root.Key, s); len(missing) != 0 {
			t.Fatalf("after the re-admission's carry: %s", strings.Join(missing, "; "))
		}
	})

	t.Run("the deploy over a wait the release before wrote", func(t *testing.T) {
		t.Parallel()
		pool, st := poolBeforeTheLegacyWaitConversion(t)
		const key = "LEGION-208"
		// Seed the rows the old release left, without calling writers that take today's tree barriers.
		legacyRoot(t, pool, key, phase.Implementing, nil, "in_progress")
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
				failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, merge_state)
				values ($1, 'sjawhar/legion', 42, $2, 'head', $3, '[]', 0, 0, '[]', 1, '', '', 'clean')`,
				key, claim.IssueBranch(key), stepClock); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ($1, 1, 1, 'owner', 'plan-artifact', $2, $3)`, key, treeRoleToken(t, key, claim.RoleArchitect), stepClock); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs,
				state, running_kind, position, step_wait, step_wait_since) values
				($1, 1, 'x', 1, 'Do x.', '{}', 'running', 'step', 1, '', null),
				($1, 1, 'y', 1, 'Do y.', '{}', 'running', 'step', 1, 'agent', $2),
				($1, 1, 'z', 1, 'Do z.', '{x,y}', 'waiting', '', 0, '', null)`, key, stepClock); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
				($1, 1, 'x', 1, 'implementer', 'implementation', 'k', 'k'),
				($1, 1, 'y', 1, 'implementer', 'implementation', 'k', 'k'),
				($1, 1, 'z', 1, 'reviewer', 'review', '', 'reviewer')`, key); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation) values ($1, 'k', 'k', 1)`, key)
			return err
		}); err != nil {
			t.Fatalf("seed the release-before wait: %v", err)
		}
		var mark int64
		if err := pool.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks where issue = $1 and generation = 1 and task = 'y' and step_wait = 'agent'`,
			key).Scan(&mark); err != nil || mark != 0 {
			t.Fatalf("y's row reads mark %d (%v) before the deploy, want a wait for its agent with mark 0: the case is not seeded", mark, err)
		}
		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatalf("deploy: %v", err)
		}
		engine, _ := waitEngine()
		s := committedCoreState(t, pool, engine, key)
		if waiting := waitingTasks(s); !slices.Equal(waiting, []string{"y"}) {
			t.Fatalf("the loaded state's tasks that wait for their agent are %v, want y: the case is not reached", waiting)
		}
		if missing := missingHeldStarts(t, pool, key, s); len(missing) != 0 {
			t.Fatalf("after the deploy: %s", strings.Join(missing, "; "))
		}
	})
}

// A deploy converts a descendant's legacy wait under its non-root architect. A root
// waiter would bypass the migration's read of the old claim columns.
func TestADeployConvertsANonRootAgentWaitToAHeldStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, st := poolBeforeTheLegacyWaitConversion(t)
	engine, _ := waitEngine()
	stepRoot(t, pool, phase.Implementing)
	owner := stepChildRecord("LEGION-209", phase.Implementing, nil)
	seedIssue(t, pool, owner)
	seedWakeClaimOf(t, pool, owner.Key, claim.RoleArchitect, "session-owner", 0)
	architectLive(t, pool, owner.Key)
	child := stepChildRecord("LEGION-210", phase.Testing, nil)
	child.Parent = &owner.Key
	seedIssue(t, pool, child)
	seedKeyed(t, pool, child.Key, child.Generation,
		keyedTask{id: "x", steps: []string{"tester:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "y", steps: []string{"implementer", "tester:k"}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.SetStepWait(ctx, tx, child.Key, child.Generation, "y", record.StepWaitAgent, &stepClock)
	})

	var legacyMark int64
	if err := pool.QueryRow(ctx, `select agent_wait_effect from plan_tasks
		where issue = $1 and generation = $2 and task = 'y' and state = 'running'
			and running_kind = 'step' and position = 2 and step_wait = 'agent' and step_wait_since is not null`,
		child.Key, int64(child.Generation)).Scan(&legacyMark); err != nil || legacyMark != 0 {
		t.Fatalf("the old wait at %s/y/2 has mark %d (%v), want a registered wait with mark 0", child.Key, legacyMark, err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("deploy over the non-root wait: %v", err)
	}

	s := committedCoreState(t, pool, engine, child.Key)
	if waiting := waitingTasks(s); !slices.Equal(waiting, []string{"y"}) {
		t.Fatalf("the deployed state's tasks waiting for an agent are %v, want y", waiting)
	}
	waiters := s.AgentWaiters
	if len(waiters) != 1 || waiters[0].Task != "y" || waiters[0].Place != 2 || waiters[0].Role != string(claim.RoleTester) ||
		waiters[0].Generation != int64(child.Generation) || waiters[0].Episode == 0 {
		t.Fatalf("the deployed state's waits are %+v, want one held start at %s/y/2 for its tester", waiters, child.Key)
	}

	const subject = "LEGION-210/y/2/tester/agent-wait"
	var count int
	var gotOwner string
	if err := pool.QueryRow(ctx, `select count(*), coalesce(max(e->>'Owner'), '')
		from core_obligation_tables t, jsonb_array_elements(t.state->'Table'->'Entries') e
		where t.core = $1 and t.project = $2 and e->'ID'->>'Kind' = 'start'
			and e->'ID'->>'Subject' = $3 and (e->'ID'->>'Episode')::bigint = $4`,
		workflowcore.Name, child.Project, subject, int64(waiters[0].Episode)).Scan(&count, &gotOwner); err != nil {
		t.Fatalf("read the deployed start obligation: %v", err)
	}
	if wantOwner := treeRoleToken(t, owner.Key, claim.RoleArchitect); count != 1 || gotOwner != wantOwner {
		t.Fatalf("the obligation table holds %d starts of %s with owner %q, want one with owner %q", count, subject, gotOwner, wantOwner)
	}
}
