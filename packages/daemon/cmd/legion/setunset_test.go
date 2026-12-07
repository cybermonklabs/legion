package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// Both branches return a URL and a store. Each step closes the store before its cleanup drops
// the database; the cloned database is the last step, so its background drop races no next step.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	// Not parallel: setunset.Run re-executes this binary and its template build twice; keep those
	// builds apart from the package's other database and command-building tests.
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"LEGION_TEST_PG_DSN"},
		Spans:     []string{"migrate direct", "migrate store", "create testdb.Template", "drop testdb.Template"},
		Run: func(t *testing.T) {
			for _, step := range []struct {
				name string
				main bool
			}{{"earlier schema", true}, {"current schema", false}} {
				t.Run(step.name, func(t *testing.T) {
					dsn, st := mergeHistoryDatabase(t, step.main)
					config, err := pgxpool.ParseConfig(dsn)
					if err != nil {
						t.Fatal("the helper's URL does not parse")
					}
					// An empty table reads as an empty list, a value both copies print, rather than a
					// NULL the scan refuses, which would end the copy before the comparison.
					var versions, columns string
					err = st.Pool().QueryRow(context.Background(), `select
						(select coalesce(string_agg(version::text, ',' order by version), '') from schema_version),
						(select coalesce(string_agg(table_name || '.' || column_name || ':' || data_type || ':' || is_nullable, ',' order by table_name, ordinal_position), '')
						 from information_schema.columns where table_schema = 'public')`).Scan(&versions, &columns)
					setunset.Value(t, "mergeHistoryDatabase(%t): database %s, parameters %v, pool size %d, versions %s, columns %s, error %v",
						step.main, setunset.Normalize(config.ConnConfig.Database), config.ConnConfig.RuntimeParams, config.MaxConns, versions, columns, err)
					if err != nil {
						t.Fatal(err)
					}
					st.Close()
				})
			}
		},
	})
}
