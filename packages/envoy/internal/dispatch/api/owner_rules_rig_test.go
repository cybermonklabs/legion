package api

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// holdToProjects puts row security on tables of a test's database, so that a request reads and
// writes only the rows of the projects its viewer sees, and a full member the rows of no project
// too. tables gives, for each table, the SQL that answers the project key of a row, null for a row
// of no project: the form of policy that each table of a project takes.
func holdToProjects(t *testing.T, database *store.Store, tables map[string]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		name, project := pgx.Identifier{table}.Sanitize(), tables[table]
		for _, statement := range []string{
			`alter table ` + name + ` enable row level security`,
			`create policy held_to_projects on ` + name + ` to dispatch_app using (
				(` + project + `) = any((select dispatch_viewer_projects())::text[])
				or ((` + project + `) is null and (select dispatch_viewer_open())))`,
		} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
}

// projectOfKey is the SQL that answers the project of the issue key that column holds.
func projectOfKey(column string) string { return `substring(` + column + ` from '^(.*)-[0-9]+$')` }
