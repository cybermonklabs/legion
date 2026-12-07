package admit

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/testdbcost/setunset"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The migration readers return their complete name and SQL, and the upgrade runs over a real
// earlier-release root. The clone's cleanup is last; no next step races its background drop.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	// Not parallel: setunset.Run re-executes the binary and its migrated-template build twice;
	// keep those builds apart from this package's other database tests.
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"LEGION_TEST_PG_DSN"},
		Spans:     []string{"migrate direct", "migrate store"},
		Run: func(t *testing.T) {
			name, sql := embeddedMigration(t, architectUpgradeVersion)
			setunset.Value(t, "embeddedMigration: name %s, SQL %s", name, sql)
			setunset.Value(t, "headerWayBack: %s", headerWayBack(t, architectUpgradeVersion))
			name, sql = movedAtMigration(t)
			setunset.Value(t, "movedAtMigration: name %s, SQL %s", name, sql)

			pool := migratedPool(t)
			seedArchitectWakeRoot(t, pool, upgradedRoot("LEGION-998", supervise.StateIdle))
			applyArchitectUpgrade(t, pool)
			// An empty schema_version reads as no versions, a value both copies print, rather than a
			// NULL the scan refuses: a helper that left the table empty differs as this value, where
			// a failed scan would end the copy before the comparison.
			var versions, phases string
			err := pool.QueryRow(context.Background(), `select
				(select coalesce(string_agg(version::text, ',' order by version), '') from schema_version),
				(select coalesce(jsonb_agg(to_jsonb(p) order by issue, role)::text, '[]') from phases p)`).Scan(&versions, &phases)
			setunset.Value(t, "applyArchitectUpgrade: database %s, versions %s, phases %s, error %v", setunset.Normalize(pool.Config().ConnConfig.Database), versions, setunset.Normalize(phases), err)
			if err != nil {
				t.Fatal(err)
			}
			pool.Close()
		},
	})
}
