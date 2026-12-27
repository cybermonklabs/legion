package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestCompletionMigrationsApplyAfterALaterMainMigration(t *testing.T) {
	t.Parallel()
	const completion, revision, later = 20261211074433, 20261211130303, 20261211093621
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var previous []migrations.Migration
	var completionCount, revisionCount int
	for _, migration := range all {
		switch migration.Version {
		case completion:
			completionCount++
		case revision:
			revisionCount++
		default:
			previous = append(previous, migration)
		}
	}
	if completionCount != 1 || revisionCount != 1 || len(previous) == 0 {
		t.Fatalf("the migration set has completion=%d, revision=%d and %d other migrations; want one each and a nonempty base", completionCount, revisionCount, len(previous))
	}
	if _, err := st.migrate(ctx, previous); err != nil {
		t.Fatalf("migrate the previous release: %v", err)
	}
	if got := timesRecorded(t, st, later); got != 1 {
		t.Fatalf("the later main migration is recorded %d times, want one", got)
	}
	if timesRecorded(t, st, completion) != 0 || timesRecorded(t, st, revision) != 0 {
		t.Fatal("the previous release already recorded a completion migration")
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 2 {
		t.Fatalf("upgrade applied %d migrations, error %v; want the two missing completion migrations", applied, err)
	}
	if timesRecorded(t, st, completion) != 1 || timesRecorded(t, st, revision) != 1 || timesRecorded(t, st, later) != 1 {
		t.Fatal("the upgrade did not record both completion migrations once beside the later main migration")
	}
	var completionColumn, revisionColumn bool
	if err := st.Pool().QueryRow(ctx, `select
		exists (select 1 from information_schema.columns where table_schema=current_schema() and table_name='claims' and column_name='completed_phase_session'),
		exists (select 1 from information_schema.columns where table_schema=current_schema() and table_name='claims' and column_name='work_revision')`).Scan(&completionColumn, &revisionColumn); err != nil || !completionColumn || !revisionColumn {
		t.Fatalf("the completion columns exist=%v/%v, error %v; want both", completionColumn, revisionColumn, err)
	}
}

func TestProductionCheckPodReleaseMigrationFollowsTheRetiredTable(t *testing.T) {
	t.Parallel()
	const replacement, retirement = 20261225062309, 20261225235356
	ctx := t.Context()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	before := slices.DeleteFunc(slices.Clone(all), func(migration migrations.Migration) bool {
		return migration.Version == replacement
	})
	if len(before)+1 != len(all) {
		t.Fatal("the migration list must contain the production-check replacement migration once")
	}
	if _, err := st.migrate(ctx, before); err != nil {
		t.Fatalf("migrate the schema that already retires the release table: %v", err)
	}
	if timesRecorded(t, st, retirement) != 1 || timesRecorded(t, st, replacement) != 0 {
		t.Fatal("the retirement must already stand and the replacement migration must still be owed")
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("apply the replacement migration after retirement: applied=%d error=%v", applied, err)
	}
	var restored bool
	if err := st.Pool().QueryRow(ctx, `select to_regclass('issue_releases') is not null`).Scan(&restored); err != nil || restored {
		t.Fatalf("retired issue_releases exists=%t error=%v", restored, err)
	}
}
