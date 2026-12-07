package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// The helper builds the earlier schema in each copy. Both returned handles are read and closed
// before the database's cleanup, so no background work races the next step.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"LEGION_TEST_PG_DSN"},
		Spans:     []string{"migrate direct"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			st, pool := storeBeforeTheReviewedHead(t)
			// An empty table reads as an empty list, a value both copies print, rather than a NULL
			// the scan refuses, which would end the copy before the comparison.
			var versions, columns string
			err := st.Pool().QueryRow(ctx, "select coalesce(string_agg(version::text, ',' order by version), '') from schema_version").Scan(&versions)
			setunset.Value(t, "storeBeforeTheReviewedHead's store: versions %s, error %v", versions, err)
			if err != nil {
				t.Fatal(err)
			}
			err = pool.QueryRow(ctx, `select coalesce(string_agg(column_name || ':' || data_type || ':' || is_nullable, ',' order by ordinal_position), '') from information_schema.columns where table_schema = 'public' and table_name = 'phases'`).Scan(&columns)
			setunset.Value(t, "storeBeforeTheReviewedHead's pool: database %s, parameters %v, phases columns %s, error %v",
				setunset.Normalize(pool.Config().ConnConfig.Database), pool.Config().ConnConfig.RuntimeParams, columns, err)
			if err != nil {
				t.Fatal(err)
			}
			pool.Close()
			st.Close()
		},
	})
}
