package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const planEarlierGiversVersion = 20261124033010

func TestMigrationPlanEarlierGivers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planEarlierGiversVersion-1)

	const before = `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', '6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80', 'legion-legion-legion-208-architect', now())`
	if _, err := store.Pool().Exec(ctx, before, "LEGION-501"); err != nil {
		t.Fatalf("record a version before the migration: %v", err)
	}
	var earlier []string
	err := store.Pool().QueryRow(ctx, `select earlier_givers from issue_plans where issue = 'LEGION-501'`).Scan(&earlier)
	if err == nil || !strings.Contains(err.Error(), "earlier_givers") {
		t.Fatalf("reading earlier_givers before the migration = %v, want the column to be unknown", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the earlier givers of a plan version: %v", err)
	}

	read := func(issue string) []string {
		t.Helper()
		var givers []string
		if err := store.Pool().QueryRow(ctx, `select earlier_givers from issue_plans where issue = $1`, issue).Scan(&givers); err != nil {
			t.Fatalf("read the earlier givers of the version of %s: %v", issue, err)
		}
		return givers
	}
	if got := read("LEGION-501"); len(got) != 0 {
		t.Errorf("the version written before the migration reads earlier givers %q, want none: the migration back-fills nothing", got)
	}
	if _, err := store.Pool().Exec(ctx, before, "LEGION-502"); err != nil {
		t.Fatalf("the earlier release's write of a version after the migration: %v", err)
	}
	if got := read("LEGION-502"); len(got) != 0 {
		t.Errorf("the earlier release's version reads earlier givers %q, want none", got)
	}
	if _, err := store.Pool().Exec(ctx, `update issue_plans set earlier_givers = earlier_givers || 'legion-legion-legion-211-architect'::text
		where issue = 'LEGION-502'`); err != nil {
		t.Fatalf("add an earlier giver: %v", err)
	}
	if got := read("LEGION-502"); !slices.Equal(got, []string{"legion-legion-legion-211-architect"}) {
		t.Errorf("the version reads earlier givers %q, want the one added", got)
	}
}

func TestThePlanWayBacksRunOnceForEachProjectOfADatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	undoSharedReturnReports(t, store)
	undoTaskAttestations(t, store)
	givers := wayBackOf(t, planEarlierGiversVersion, "the givers of a plan version")
	plans := wayBackOf(t, ownerStepsVersion, ownerStepsRelease)
	for _, project := range []string{"LEGION", "OTHER"} {
		runPlanRolesWayBack(t, store)
		for _, block := range []struct{ name, sql string }{
			{"the way back of the givers of a plan version", givers},
			{"the way back of the plan tables", strings.ReplaceAll(plans, "<PROJECT>", project)},
		} {
			if _, err := store.Pool().Exec(ctx, block.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatalf("the rollback of %s stops at %s: %v", project, block.name, err)
			}
		}
	}
	var tables, column, versions bool
	if err := store.Pool().QueryRow(ctx, `select to_regclass('issue_plans') is not null or to_regclass('plan_tasks') is not null
		or to_regclass('plan_steps') is not null,
		exists (select 1 from information_schema.columns where table_name = 'issue_plans' and column_name = 'earlier_givers'),
		exists (select 1 from schema_version where version in (20261117034837, 20261124033010))`).Scan(&tables, &column, &versions); err != nil {
		t.Fatalf("read the schema after both rollbacks: %v", err)
	}
	if tables || column || versions {
		t.Errorf("after both rollbacks a plan table stands (%v), the givers' column does (%v) or a version row does (%v), want none", tables, column, versions)
	}
}
