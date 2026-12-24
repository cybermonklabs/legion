package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	applyMigrationsByHand(t, st, all[:at])
	return st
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

func seedHeldEntryForUpgrade(t *testing.T, st *store.Store) record.Run {
	t.Helper()
	const key, task, role = "LEGION-208", "verify", claim.RoleTester
	const generation, entry, place = 2, 7, 2
	const work = "Test the revised behavior."
	ctx, pool, records := t.Context(), st.Pool(), record.NewStore()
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
	visits := []struct {
		step   record.PlanStep
		token  claim.Token
		starts int64
		entry  record.RunEntry
		at     time.Time
		run    record.StepRun
	}{
		{step: steps[0], token: mustClaimToken(t, key, claim.RoleImplementer), starts: 1, at: now.Add(-4 * time.Minute), run: record.RunEnded},
		{step: steps[1], token: mustClaimToken(t, key, role), starts: 1, at: now.Add(-3 * time.Minute), run: record.RunEnded},
		{step: steps[1], token: token, starts: 2, entry: record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Implementing},
			at: now, run: record.RunOpen},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for _, v := range visits {
			step := record.StepPlace{Task: task, Kind: record.PlaceStep, Place: v.step.Position}
			kept := record.StepRecord{ID: workflow.StepID(key, generation, step, v.starts), Task: task, Step: step.Place, Kind: step.Kind,
				Role: v.step.Role, Type: string(v.step.Type), Agent: string(v.token), Generation: generation, StartedAt: &v.at}
			if _, err := tx.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at,
				run, record, entry, entry_task, given_task, entry_from, plan_artifact, plan_version, branch, role)
				values ($1, $2, $3, 'step', $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
				key, generation, task, step.Place, v.starts, string(v.token), v.at, v.run, kept, v.entry.Entry, v.entry.Task,
				v.entry.Given, string(v.entry.From), version.ArtifactID, version.Version, branch, v.step.Role); err != nil {
				return fmt.Errorf("seed %s's predecessor run at step %d, start %d: %w", key, step.Place, v.starts, err)
			}
		}
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: task,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Testing}); err != nil {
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
	failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, State: supervise.StateFailed,
		Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
	if err := st.PutClaim(ctx, failed); err != nil {
		t.Fatalf("record the failed testing claim: %v", err)
	}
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
	held := roleEntryRun(t, pool, key, role)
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

func bootAndDeliverPointsDueBy(t *testing.T, pool *store.Pool, key string, later time.Time) int {
	t.Helper()
	ctx := t.Context()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return later }}, quietLogger(), workflowtest.Core)
	w := coreRuntime(t, pool, engine)
	if err := w.booted(ctx, 1); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	rows, err := pool.Query(ctx, `select payload from outbox where kind='core_point' and issue=$1
		and (payload->>'due')::bigint <= $2 order by id`, key, later.UnixMilli())
	if err != nil {
		t.Fatalf("read the points of %s due by %v: %v", key, later, err)
	}
	var due []record.CorePoint
	for rows.Next() {
		var payload []byte
		var p record.CorePoint
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatalf("decode a point of %s: %v", key, err)
		}
		due = append(due, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, p := range due {
		if err := w.deliverCorePoint(ctx, key, p); err != nil {
			t.Fatalf("deliver the %s point %d of %s: %v", p.Point, p.ID, key, err)
		}
	}
	return len(due)
}
