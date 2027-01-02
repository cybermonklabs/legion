package daemon

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const inFlightPlanMigration = "_issue_plans.up.sql"

const stepRunsMigrationSuffix = "_step_runs.up.sql"

func (r *stepRecordsRig) launchesOf(issue string) []fake.Call {
	var launches []fake.Call
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			launches = append(launches, call)
		}
	}
	return launches
}

func storeBefore(t *testing.T, lacks ...string) (*store.Store, string) {
	t.Helper()
	dsn := testdb.Database(t, "legion_in_flight")
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store the release before leaves: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	lacked := func(migration migrations.Migration) bool {
		return slices.ContainsFunc(lacks, func(suffix string) bool { return strings.HasSuffix(migration.Name, suffix) })
	}
	for _, suffix := range lacks {
		if !slices.ContainsFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) }) {
			t.Fatalf("no embedded migration ends %s", suffix)
		}
	}
	var before []migrations.Migration
	for _, migration := range all {
		if !lacked(migration) {
			before = append(before, migration)
		}
	}
	slices.SortFunc(before, func(x, y migrations.Migration) int { return cmp.Compare(x.Version, y.Version) })
	applyMigrationsByHand(t, st, before)
	return st, dsn
}

func migrationsFrom(t *testing.T, suffix string) []string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) })
	if at < 0 {
		t.Fatalf("no embedded migration ends %s", suffix)
	}
	var names []string
	for _, migration := range all {
		if migration.Version >= all[at].Version {
			names = append(names, migration.Name)
		}
	}
	return names
}
