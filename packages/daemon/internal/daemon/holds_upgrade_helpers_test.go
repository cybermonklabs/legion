package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func openHeldUpgradePredecessor(t *testing.T) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(t.Context(), testdb.Database(t, "legion_held_entry_upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool {
		return strings.HasSuffix(m.Name, "_obsolete_holds.up.sql")
	})
	if at < 1 {
		t.Fatal("the obsolete-holds migration and its predecessor schema must both be embedded")
	}
	applyMigrationsByHand(t, st, withPlanColumns(all[:at], all))
	return st
}

func openRetainedHistory(t *testing.T, st *store.Store) func() {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.RetainedTaskHistory })
	if at < 0 {
		t.Fatal("no retained task history migration")
	}
	applyMigrationsByHand(t, st, all[at:at+1])
	return func() {
		t.Helper()
		block, err := migrations.WayBack(migrations.RetainedTaskHistory)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(t.Context(), block); err != nil {
			t.Fatal(err)
		}
	}
}

func predecessorEntryRun(t *testing.T, st *store.Store, key string, role claim.Role) record.Run {
	t.Helper()
	restore := openRetainedHistory(t, st)
	defer restore()
	return roleEntryRun(t, st.Pool(), key, role)
}

type predecessorStanding struct {
	Phase      phase.Phase
	Generation uint64
}

func predecessorIssue(t *testing.T, st *store.Store, key string) predecessorStanding {
	t.Helper()
	var at string
	var generation int64
	if err := st.Pool().QueryRow(t.Context(), `select phase, generation from issues where key = $1`, key).Scan(&at, &generation); err != nil {
		t.Fatalf("read issue %s on the predecessor schema: %v", key, err)
	}
	return predecessorStanding{Phase: phase.Phase(at), Generation: uint64(generation)}
}

func applyObsoleteHoldsByHand(t *testing.T, st *store.Store) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return !strings.HasSuffix(m.Name, "_obsolete_holds.up.sql") && !strings.HasSuffix(m.Name, "_obligation_timers_removed.up.sql")
	}))
}

func assertHeldUpgradeEpisode(t *testing.T, pool *store.Pool, key string, generation uint64, subject string, episode int64) {
	t.Helper()
	var projected, opened []int64
	if err := pool.QueryRow(t.Context(), `select
		(select array_agg(episode) from core_live_obligations
		 where core='workflow' and project='LEGION' and issue=$1 and generation=$2 and kind='step' and subject=$3),
		(select array_agg((e->'ID'->>'Episode')::bigint) from core_obligation_tables t,
		 jsonb_array_elements(t.state->'Table'->'Entries') e
		 where t.core='workflow' and t.project='LEGION' and e->'ID'->>'Kind'='step' and e->'ID'->>'Subject'=$3)`,
		key, int64(generation), subject).Scan(&projected, &opened); err != nil {
		t.Fatalf("read the open episode for %s: %v", subject, err)
	}
	want := []int64{episode}
	if !slices.Equal(projected, want) || !slices.Equal(opened, want) {
		t.Fatalf("%s has projected episodes %v and open episodes %v; want only episode %d in both", subject, projected, opened, episode)
	}
}

func putHeldPredecessorIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status,
		rank, handed_over, last_dispatch_seq, repo, default_branch, github_repo, issue_state, dispatch_status)
		values ($1,$2,$3,$4,$5,$6,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		issue.Key, issue.Tree, issue.Project, issue.Title, string(issue.Phase), int64(issue.Generation), issue.Status,
		issue.Rank, issue.HandedOver, issue.LastDispatchSeq, issue.Repo, issue.DefaultBranch, issue.GitHubRepo, string(issue.OwnState),
		issue.DispatchStatus)
	if err != nil {
		return fmt.Errorf("write issue %s on the predecessor schema: %w", issue.Key, err)
	}
	return nil
}

type heldPredecessorRecords struct {
	record.Store
}

func (heldPredecessorRecords) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, standing record.PhaseCopy) error {
	issue.Phase = standing.Phase
	return putHeldPredecessorIssue(ctx, tx, issue)
}

func seedHeldEntryForUpgrade(t *testing.T, st *store.Store) record.Run {
	t.Helper()
	const key, task, role = "LEGION-208", "verify", claim.RoleTester
	const generation, entry, place = 2, 7, 2
	const work = "Test the revised behavior."
	ctx, pool := t.Context(), st.Pool()
	token, err := claim.AgentToken("legion", key, "checks")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	branch := claim.IssueBranch(key)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "verify-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1,
		BlockText: work, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}, Branch: branch}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: place, Role: string(role), Type: "testing", AgentKey: "checks", Agent: "checks"},
	}
	visits := []legacyStepRun{
		{Step: steps[0], Claim: mustClaimToken(t, key, claim.RoleImplementer), Starts: 1, StartedAt: now.Add(-4 * time.Minute), Mark: record.RunEnded},
		{Step: steps[1], Claim: mustClaimToken(t, key, role), Starts: 1, StartedAt: now.Add(-3 * time.Minute), Mark: record.RunEnded},
		{Step: steps[1], Claim: token, Starts: 2, Entry: record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Implementing},
			StartedAt: now, Mark: record.RunOpen},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for _, visit := range visits {
			if err := putLegacyStepRun(ctx, tx, version, branch, visit); err != nil {
				return err
			}
		}
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: task,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true, Phase: phase.Testing}
		if err := putHeldPredecessorIssue(ctx, tx, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='testing', hold_reason=null
			where key=$1 and generation=$2`, key, generation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's held testing step: %v", err)
	}
	putFailedClaimAsMain(t, pool, failedClaimAsMain{token: token, key: key, role: role, generation: int64(generation)}, now)
	var state, from, taskState, reason, kind string
	var heldPlace int
	if err := pool.QueryRow(ctx, `select i.phase, i.held_from, t.state, t.hold_reason, t.running_kind, t.position
		from issues i join plan_tasks t on t.issue=i.key and t.generation=i.generation
		where i.key=$1 and i.generation=$2 and t.task=$3`, key, generation, task).
		Scan(&state, &from, &taskState, &reason, &kind, &heldPlace); err != nil {
		t.Fatalf("read the predecessor's held issue and task: %v", err)
	}
	if state != "held" || from != "testing" || taskState != "held" || reason != "" || kind != "step" || heldPlace != 2 {
		t.Fatalf("predecessor issue %s from %s, task %s with reason %q at %s %d; want a failed-claim hold from testing at step 2",
			state, from, taskState, reason, kind, heldPlace)
	}
	held := predecessorEntryRun(t, st, key, role)
	if held.Mark != record.RunOpen || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Kind() != record.PlaceStep || held.Ref.Position() != 2 || held.Entry.Entry != entry ||
		held.Claim != token || held.Entry.Task != work {
		t.Fatalf("the predecessor holds run %+v; want task %s's open step 2 at generation %d, entry %d, claim %s",
			held, task, generation, entry, token)
	}
	if rows := entryStartRows(t, pool, key); len(rows) != 0 {
		t.Fatalf("the held claim %s starts with %d ordinary queued starts; want none", token, len(rows))
	}
	return held
}

func bootAndHandOnAgents(t *testing.T, pool *store.Pool, key string, later time.Time) {
	t.Helper()
	ctx := t.Context()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return later }}, quietLogger(), workflowtest.Core)
	w := coreRuntime(t, pool, engine)
	if err := w.booted(ctx, 1); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	var generation int64
	if err := pool.QueryRow(ctx, `select generation from issues where key = $1`, key).Scan(&generation); err != nil {
		t.Fatalf("read the generation of %s: %v", key, err)
	}
	if _, err := w.runner.Apply(ctx, key, "agent_available:"+key,
		workflowcore.Event(key, coreworkflow.NewAgentAvailable(core.Time(later.UnixMilli()), generation))); err != nil {
		t.Fatalf("hand on the free agents of %s: %v", key, err)
	}
}

type failedClaimAsMain struct {
	token                claim.Token
	key                  string
	role                 claim.Role
	generation, given    int64
	session, sessionFile string
}

func putFailedClaimAsMain(t *testing.T, pool *store.Pool, c failedClaimAsMain, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file,
		state, serving_generation, given_entry, served_entry, failure, failure_cause, failed_at,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 1, 1, $4, $5, $6, $7, $8, $8, 'the launch budget ran out', $9, $10, 3, 0, 0, 0)`,
		string(c.token), c.key, string(c.role), c.session, c.sessionFile, string(supervise.StateFailed), c.generation, c.given,
		string(supervise.CauseLaunchRefused), at); err != nil {
		t.Fatalf("record the failed %s claim as main's daemon did: %v", c.role, err)
	}
}
