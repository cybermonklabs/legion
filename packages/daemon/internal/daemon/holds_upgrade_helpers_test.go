package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
	cut := all[at].Version
	applyMigrationsForClaimSeeding(t, st, all, func(version int) bool {
		return version >= cut && !planColumnMigrations[version]
	})
	return st
}

func applyMigrationsForClaimSeeding(t *testing.T, st *store.Store, all []migrations.Migration, omit func(version int) bool) {
	t.Helper()
	const (
		deliveryAnsweredFailuresMigration = 20261224110445
		claimUpdateSandboxMigration       = 20261225112630
	)
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		switch m.Version {
		case deliveryAnsweredFailuresMigration, claimUpdateSandboxMigration:
			return false
		default:
			return omit(m.Version)
		}
	}))
}

func applyObsoleteHoldsByHand(t *testing.T, st *store.Store) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return !strings.HasSuffix(m.Name, "_obsolete_holds.up.sql")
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

func seedHeldEntryForUpgrade(t *testing.T, st *store.Store) record.Run {
	t.Helper()
	const key, task, role = "LEGION-208", "verify", claim.RoleTester
	const generation, entry = 2, 7
	const work = "Test the revised behavior."
	ctx, pool, records := t.Context(), st.Pool(), record.NewStore()
	token, err := claim.AgentToken("legion", key, "checks")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "verify-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1,
		BlockText: work, State: record.TaskWaiting}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: string(role), Type: "testing", AgentKey: "checks", Agent: "checks"},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: task,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}, phase.Testing)
		if err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Role == role && run.Ref.Generation() == generation {
				_, err := restartRun(ctx, tx, records, run, token, record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Implementing}, now)
				if err != nil {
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
				_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
				return err
			}
		}
		return errors.New("the seed has no open testing run")
	}); err != nil {
		t.Fatalf("load the predecessor's held testing step: %v", err)
	}
	putFailedClaimAsMain(t, pool, failedClaimAsMain{token: token, key: key, role: role, generation: int64(generation)}, now)
	var state, from, taskState, reason, kind string
	var place int
	if err := pool.QueryRow(ctx, `select i.phase, i.held_from, t.state, t.hold_reason, t.running_kind, t.position
		from issues i join plan_tasks t on t.issue=i.key and t.generation=i.generation
		where i.key=$1 and i.generation=$2 and t.task=$3`, key, generation, task).
		Scan(&state, &from, &taskState, &reason, &kind, &place); err != nil {
		t.Fatalf("read the predecessor's held issue and task: %v", err)
	}
	if state != "held" || from != "testing" || taskState != "held" || reason != "" || kind != "step" || place != 2 {
		t.Fatalf("predecessor issue %s from %s, task %s with reason %q at %s %d; want a failed-claim hold from testing at step 2",
			state, from, taskState, reason, kind, place)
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
