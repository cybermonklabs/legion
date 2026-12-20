package daemon

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func childrenHoldBeforeDeploy(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, testdb.Database(t, "children_hold_deploy"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	widened := false
	for _, migration := range all {
		if migration.Version > 20261218200127 {
			break
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, `alter table schema_version alter column version type bigint`); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, `insert into schema_version (version) values ($1::bigint)`, migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	if err := st.BuildClaimIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}

// A task the release before held for its children, at a step (its parent awaiting its children)
// or at its retro (its parent held before its retro), moves again after the deploy: its start is
// owed at the issue's next fact, and the supervise start of its role is queued. A task held for its
// children at its merge is converted at the boot instead (workflow's convertLegacyMerges), which
// workflow's legacy_merge_boot_test.go proves.
func TestChildrenHoldDeployStartsOnNextIssueFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, at, place, role, kind string
		position                         int
	}{
		{"awaiting children", "LEGION-801", "testing", "step", "tester", "testing", 1},
		{"held before retro", "LEGION-802", "retro", "retro", "implementer", "implementation", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := childrenHoldBeforeDeploy(t)
			ctx := context.Background()
			pool := st.Pool()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, query, args...); err != nil {
					t.Fatalf("seed %s: %v", tc.name, err)
				}
			}
			if tc.place == "step" {
				exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over,
					repo, github_repo, default_branch, children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_owner)
					values ($1,$1,'LEGION',$1,'awaiting_children',1,'in_progress','A',1,true,
					'acme/widgets','acme/widgets','main','testing','Test the work.','child open',now(),'a')`, tc.key)
			} else {
				exec(`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank, last_dispatch_seq, handed_over,
					repo, github_repo, default_branch)
					values ($1,$1,'LEGION',$1,'held',$2,'children',1,'in_progress','A',1,true,'acme/widgets','acme/widgets','main')`, tc.key, tc.at)
				exec(`insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ('LEGION-899',$1,$1,'LEGION','child','admitted',1,'in_progress','B',1)`, tc.key)
			}
			exec(`insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
				values ($1,1,1,'owner','plan','legion-legion-legion-801-architect',now())`, tc.key)
			state, reason := "running", ""
			if tc.place != "step" {
				state, reason = "held", "children"
			}
			exec(`insert into plan_tasks (issue,generation,task,plan_version,block_text,state,running_kind,position,hold_reason)
				values ($1,1,'a',1,'Do the work.',$2,$3,$4,$5)`, tc.key, state, tc.place, tc.position, reason)
			exec(`insert into plan_steps (issue,generation,task,position,role,type,agent_key,agent)
				values ($1,1,'a',1,$2,$3,$2,$2)`, tc.key, tc.role, tc.kind)
			if _, err := st.OpenTreeLifecycle(ctx, "legion", tc.key, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatalf("deploy: %v", err)
			}
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			// The next fact is Dispatch's event of a person's edit of the issue's title, which the
			// engine and admission apply together, as the daemon's consumer applies every event:
			// admission records the newer observation, so the fact's settle settles the issue.
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			result, err := intake.ApplyFact(ctx, pool, "dispatch", fmt.Sprintf("next-%s", tc.key), intake.DispatchIssue{
				Key: tc.key, Seq: 2, Type: "issue.updated", Status: "in_progress", Title: tc.key + " renamed", Rank: "A", HandedOver: true,
				ResolvedRepo: "acme/widgets",
			}, engine, admission)
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply next issue fact: refusal=%+v error=%v", result.Refusal, err)
			}
			starts := func(role string) int {
				t.Helper()
				var count int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2`, tc.key, role).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			if count := starts(tc.role); count != 1 {
				t.Errorf("%s after the next fact queued %d %s starts; want one; %s", tc.key, count, tc.role, childrenHoldDiagnosis(t, pool, tc.key))
			}
		})
	}
}

// childrenHoldDiagnosis is what the store holds of key after the next fact, for a failure: its
// phase, its task row's state and wait, the start obligations the core holds open for it, and the
// keys of the core events applied to it.
func childrenHoldDiagnosis(t *testing.T, pool *store.Pool, key string) string {
	t.Helper()
	var diagnosis string
	if err := pool.QueryRow(context.Background(), `select format('phase %s; task %s; obligations %s; events %s; supervise %s',
		(select phase from issues where key = $1),
		(select format('%s/%s/%s at %s wait %s effect %s', state, running_kind, position, position, step_wait, agent_wait_effect)
			from plan_tasks where issue = $1 and task = 'a'),
		(select coalesce(string_agg(subject || '#' || episode, ', '), 'none') from core_live_obligations where issue = $1),
		(select coalesce(string_agg(key, ', ' order by at), 'none') from core_events where subject = $1),
		(select coalesce(string_agg(payload::text, ' | '), 'none') from outbox where issue = $1 and kind = 'supervise'))`, key).
		Scan(&diagnosis); err != nil {
		return err.Error()
	}
	return diagnosis
}
