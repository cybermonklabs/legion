package api

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func holdToProjects(t *testing.T, database *store.Store, tables map[string]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		name, project := pgx.Identifier{table}.Sanitize(), tables[table]
		for _, statement := range []string{
			`alter table ` + name + ` enable row level security`,
			`create policy held_to_projects on ` + name + ` to dispatch_app, dispatch_open using (
				(` + project + `) = any((select dispatch_viewer_projects())::text[])
				or ((` + project + `) is null and (select dispatch_viewer_open())))`,
		} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
}

func projectOfKeySQL(column string) string { return `substring(` + column + ` from '^(.*)-[0-9]+$')` }
