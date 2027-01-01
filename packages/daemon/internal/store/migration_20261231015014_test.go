package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

const projectReleaseClusterVersion = 20261231015014

func TestMigrationProjectReleaseClusterReadsNoneForEachEarlierReleaseAndItsWayBackDropsTheColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	exec := func(what, statement string) {
		t.Helper()
		if _, err := st.pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	clusters := func() []string {
		t.Helper()
		return rowsAsText(t, st, `select id || ' ' || coalesce(cluster, 'null') from project_releases order by id`)
	}
	releaseBefore := func(what string) {
		t.Helper()
		exec(what, `insert into project_releases (project, started_at, bound_at) values ('legion', now(), now() + interval '1 minute')`)
	}
	migrateThrough(t, st, projectReleaseClusterVersion-1)
	if _, err := st.pool.Exec(ctx, `select cluster from project_releases`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("select cluster before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	releaseBefore("record a release as the release before records it")
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the cluster of a release: %v", err)
	}
	if got := clusters(); !slices.Equal(got, []string{"1 null"}) {
		t.Fatalf("the releases after the migration = %q, want release 1 naming no cluster: the release before read none", got)
	}
	releaseBefore("record a release as the release before records it, on the migrated schema")
	at := func() time.Time { return time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC) }
	if _, _, err := st.StartProjectReleaseIn(ctx, "LEGION", "crd-a/legion", at, time.Minute); err != nil {
		t.Fatalf("record a release in crd-a/legion: %v", err)
	}
	if got := clusters(); !slices.Equal(got, []string{"1 null", "2 null", "3 crd-a/legion"}) {
		t.Fatalf("the releases = %q, want only the release this daemon recorded naming its cluster", got)
	}

	if err := runWayBack(t, st, wayBackOf(t, projectReleaseClusterVersion, "the cluster of a release")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `select cluster from project_releases`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("select cluster after the way back = %v, want the column gone", err)
	}
	if recorded := timesRecorded(t, st, projectReleaseClusterVersion); recorded != 0 {
		t.Fatalf("schema_version rows of %d after the way back = %d, want none", projectReleaseClusterVersion, recorded)
	}
	if got := rowsAsText(t, st, `select id::text from project_releases order by id`); !slices.Equal(got, []string{"1", "2", "3"}) {
		t.Fatalf("the releases after the way back = %q, want all three kept", got)
	}
	releaseBefore("record a release as the release before records it, after the way back")
	if err := runWayBack(t, st, wayBackOf(t, projectReleaseClusterVersion, "the cluster of a release")); err != nil {
		t.Fatalf("run the way back again: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := clusters(); !slices.Equal(got, []string{"1 null", "2 null", "3 null", "4 null"}) {
		t.Fatalf("the releases after the roll-forward = %q, want all four kept, each naming no cluster", got)
	}
}
