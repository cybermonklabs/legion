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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

const legacyWaitConversionStamp = 20261218200127

const attestationBlockIdentityStamp = 20261222161400

var seedReadColumns = map[int]bool{
	20261224115612: true, 20261224115613: true, 20261224115614: true,
	20261228153509: true, 20261228153523: true, 20270101215501: true,
}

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

func waitingTasks(s coreworkflow.State) []string {
	var waiting []string
	for _, task := range s.Tasks {
		if task.State == coreworkflow.TaskRunning && task.Wait == coreworkflow.WaitAgent {
			waiting = append(waiting, task.ID)
		}
	}
	return waiting
}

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
		if migration.Version >= legacyWaitConversionStamp && migration.Version != attestationBlockIdentityStamp &&
			!seedReadColumns[migration.Version] &&
			!strings.HasSuffix(migration.Name, "_start_fresh.up.sql") {
			continue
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

func legacyWaitRoot(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Generation: 1,
		Phase: phase.Implementing, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"}
	legacyRoot(t, pool, root.Key, root.Phase, nil, "in_progress")
	return root
}

func legacyWaitChild(t *testing.T, pool *pgxpool.Pool, child record.Issue) {
	t.Helper()
	execSQL(t, pool, `insert into issues (key, tree, project, title, parent, phase, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		child.Key, child.Tree, child.Project, child.Title, child.Parent, string(child.Phase), int64(child.Generation), child.Status,
		child.Rank, child.LastDispatchSeq, child.Repo, child.DefaultBranch, child.GitHubRepo)
}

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
		engine, _ := waitEngine()
		root := legacyWaitRoot(t, pool)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			ctx, gen := t.Context(), int64(root.Generation)
			if err := seedLegacyAgentWaitPlan(ctx, tx, root, treeRoleToken(t, root.Key, claim.RoleArchitect), 1); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
				values ($1, $2, 'x', 1, 'implementer', 'implementation', 'k', 'k'),
				       ($1, $2, 'y', 1, 'implementer', 'implementation', 'k', 'k'),
				       ($1, $2, 'z', 1, 'implementer', 'implementation', '', 'implementer'),
				       ($1, $2, 'z', 2, 'reviewer', 'review', '', 'reviewer')`, root.Key, gen); err != nil {
				return err
			}
			return nil
		})
		var mark int64
		if err := pool.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks
			where issue = $1 and generation = $2 and task = 'y' and step_wait = 'agent' and step_wait_since = $3`,
			root.Key, int64(root.Generation), stepClock).Scan(&mark); err != nil || mark != 0 {
			t.Fatalf("y's row reads mark %d (%v) before the deploy, want its wait since %s with mark 0: the case is not seeded", mark, err, stepClock)
		}
		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatalf("deploy: %v", err)
		}
		seedStepRootPullRequest(t, pool, root)
		s := committedCoreState(t, pool, engine, root.Key)
		if waiting := waitingTasks(s); !slices.Equal(waiting, []string{"y"}) {
			t.Fatalf("the loaded state's tasks that wait for their agent are %v, want y: the case is not reached", waiting)
		}
		if missing := missingHeldStarts(t, pool, root.Key, s); len(missing) != 0 {
			t.Fatalf("after the deploy: %s", strings.Join(missing, "; "))
		}
	})
}

func TestADeployConvertsANonRootAgentWaitToAHeldStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, st := poolBeforeTheLegacyWaitConversion(t)
	engine, _ := waitEngine()
	root := legacyWaitRoot(t, pool)
	owner := stepChildRecord("LEGION-209", phase.Implementing, nil)
	legacyWaitChild(t, pool, owner)
	seedWakeClaimOf(t, pool, owner.Key, claim.RoleArchitect, "session-owner", 0)
	architectLive(t, pool, owner.Key)
	child := stepChildRecord("LEGION-210", phase.Testing, nil)
	child.Parent = &owner.Key
	legacyWaitChild(t, pool, child)
	// This database predates the columns that the current plan writer requires.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := seedLegacyAgentWaitPlan(ctx, tx, child, treeRoleToken(t, owner.Key, claim.RoleArchitect), 2); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, $2, 'x', 1, 'implementer', 'implementation', '', 'implementer'),
			       ($1, $2, 'x', 2, 'tester', 'testing', 'k', 'k'),
			       ($1, $2, 'y', 1, 'implementer', 'implementation', '', 'implementer'),
			       ($1, $2, 'y', 2, 'tester', 'testing', 'k', 'k'),
			       ($1, $2, 'z', 1, 'implementer', 'implementation', '', 'implementer'),
			       ($1, $2, 'z', 2, 'reviewer', 'review', '', 'reviewer')`, child.Key, int64(child.Generation))
		return err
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
	seedStepRootPullRequest(t, pool, root)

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

func seedLegacyAgentWaitPlan(ctx context.Context, tx pgx.Tx, issue record.Issue, architect string, position int) error {
	gen := int64(issue.Generation)
	if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, $2, 1, 'owner', $3, $4, $5)`, issue.Key, gen, planArtifact, architect, stepClock); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into plan_tasks
		(issue, generation, task, plan_version, block_text, needs, state, running_kind, position, step_wait, step_wait_since)
		values ($1, $2, 'x', 1, 'Do x.', '{}', 'running', 'step', $3, '', null),
		       ($1, $2, 'y', 1, 'Do y.', '{}', 'running', 'step', $3, 'agent', $4),
		       ($1, $2, 'z', 1, 'Do z.', '{x,y}', 'waiting', '', 0, '', null)`, issue.Key, gen, position, stepClock); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation) values ($1, 'k', 'k', $2)`, issue.Key, gen)
	return err
}
