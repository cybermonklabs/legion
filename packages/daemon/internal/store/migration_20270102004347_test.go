package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const projectReleaseClusterVersion = 20270102004347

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

// TestMigrationProjectReleaseClusterBootsOnAStoreThatAppliedItsEarlierStamp starts from the store of a build that
// applied this migration under an earlier stamp, 20261231015014 or 20270101180224: the column is there, with a
// release's cluster in it, and schema_version holds that stamp and not this one. Test images of such builds were
// built by hand-started Release Packages runs. The boot's migration must take that store, keep the release's cluster
// and leave the stamp it does not know as it is.
func TestMigrationProjectReleaseClusterBootsOnAStoreThatAppliedItsEarlierStamp(t *testing.T) {
	t.Parallel()
	for _, earlierStamp := range []int{20261231015014, 20270101180224} {
		t.Run(strconv.Itoa(earlierStamp), func(t *testing.T) {
			t.Parallel()
			bootOnAStoreThatAppliedTheMigrationAs(t, earlierStamp)
		})
	}
}

func bootOnAStoreThatAppliedTheMigrationAs(t *testing.T, earlierStamp int) {
	t.Helper()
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
	migrateThrough(t, st, earlierStamp-1)
	exec("apply the migration as the earlier build applied it", fmt.Sprintf(`begin;
alter table project_releases add column cluster text;
insert into schema_version (version) values (%d);
commit;`, earlierStamp))
	exec("record a release as the earlier build records it",
		`insert into project_releases (project, started_at, bound_at, cluster) values ('legion', now(), now() + interval '1 minute', 'crd-a/legion')`)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("the boot's migration of a store that applied the earlier stamp: %v", err)
	}
	all, err := Migrations()
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	if version, err := st.SchemaVersion(ctx); err != nil || version != all[len(all)-1].Version {
		t.Fatalf("schema version after the boot = %d, %v; want this build's newest %d", version, err, all[len(all)-1].Version)
	}
	if recorded := timesRecorded(t, st, projectReleaseClusterVersion); recorded != 1 {
		t.Fatalf("schema_version rows of %d after the boot = %d, want one", projectReleaseClusterVersion, recorded)
	}
	if recorded := timesRecorded(t, st, earlierStamp); recorded != 1 {
		t.Fatalf("schema_version rows of the earlier stamp %d after the boot = %d, want it left as it was", earlierStamp, recorded)
	}
	if got := clusters(); !slices.Equal(got, []string{"1 crd-a/legion"}) {
		t.Fatalf("the releases after the boot = %q, want the earlier build's release with its cluster", got)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("the second boot applied %d migrations, error %v; want none", applied, err)
	}
	at := func() time.Time { return time.Date(2027, 1, 1, 22, 0, 0, 0, time.UTC) }
	if _, _, err := st.StartProjectReleaseIn(ctx, "LEGION", "crd-b/legion", at, time.Minute); err != nil {
		t.Fatalf("record a release in crd-b/legion: %v", err)
	}
	if got := clusters(); !slices.Equal(got, []string{"1 crd-a/legion", "2 crd-b/legion"}) {
		t.Fatalf("the releases = %q, want the earlier build's release and this daemon's, each naming its cluster", got)
	}
}
