package testdb

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func TableRows(t testing.TB, db Querier) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Query(ctx, `select table_name from information_schema.tables
		where table_schema = current_schema() and table_type = 'BASE TABLE' order by table_name`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	if len(tables) == 0 {
		t.Fatalf("list the tables: the current schema holds none, want the tables a write could reach")
	}
	read := make(map[string]string, len(tables))
	for _, table := range tables {
		var text string
		if err := db.QueryRow(ctx, `select coalesce(array_agg(x.*::text order by x.*::text), '{}')::text from `+
			pgx.Identifier{table}.Sanitize()+` x`).Scan(&text); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		read[table] = text
	}
	return read
}

func ChangedTables(before, after map[string]string) []string {
	tables := slices.Concat(slices.Collect(maps.Keys(before)), slices.Collect(maps.Keys(after)))
	slices.Sort(tables)
	var changed []string
	for _, table := range slices.Compact(tables) {
		was, inBefore := before[table]
		is, inAfter := after[table]
		if inBefore != inAfter || was != is {
			changed = append(changed, table)
		}
	}
	return changed
}
