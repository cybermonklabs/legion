package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// migrationSchema and applyMigrationFile, whose only change is testdbcost's measurement of each
// migration a test applies by hand, do the same database work with the recorder set and unset
// (packages/envoy/testdbcost/setunset): the same values and errors, and the same statements in the
// same order. In each copy of the binary the scenario brings a schema of its own to the migrations
// before 0002 (migrationSchema), applies 0002 through the apply it answers, and applies 0002 once
// more through applyMigrationFile in a savepoint whose search path names an empty schema, where it
// fails. It prints the tables and columns each step left and the failure's text. The transaction
// is rolled back and the database dropped by the helper's cleanups.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"BROKER_TEST_DATABASE_URL"},
		Spans:     []string{"migrate direct"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			tx, apply := migrationSchema(t, "setunset_migrations", 2,
				WithShouldPing(func(context.Context, pgxpool.ShouldPingParams) bool { return true }))
			var before, after int
			err := tx.QueryRow(ctx, "select count(*) from information_schema.tables where table_schema = current_schema()").Scan(&before)
			setunset.Value(t, "migrationSchema before version 2: %d tables, %v; apply returned: %t", before, err, apply != nil)
			if err != nil {
				t.Fatal(err)
			}
			apply("0002_launcher_request_service.up.sql")
			err = tx.QueryRow(ctx, "select count(*) from information_schema.columns where table_schema = current_schema() and table_name = 'launcher_credential_requests'").Scan(&after)
			setunset.Value(t, "migrationSchema's apply: %d launcher_credential_requests columns, %v", after, err)
			if err != nil {
				t.Fatal(err)
			}
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := savepoint.Exec(ctx, "create schema setunset_empty; set local search_path to setunset_empty"); err != nil {
				t.Fatal(err)
			}
			setunset.Value(t, "applyMigrationFile on an empty schema: %v", applyMigrationFile(t, savepoint, "0002_launcher_request_service.up.sql"))
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			var schema string
			err = tx.QueryRow(ctx, "select current_schema()").Scan(&schema)
			setunset.Value(t, "after the savepoint's rollback: schema %s, %v", schema, err)
		},
	})
}
