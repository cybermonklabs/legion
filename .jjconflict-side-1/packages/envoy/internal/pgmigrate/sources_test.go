package pgmigrate

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestColumnSourcesFindEachCallThatWritesAColumn(t *testing.T) {
	t.Parallel()
	const a = "0001_a.up.sql"
	file := func(sql string) []Migration { return []Migration{{Version: 1, Name: a, SQL: sql}} }
	tc := func(table, column string) TableColumn { return TableColumn{Table: table, Column: column} }
	writes, leaves := Migration{Version: 1, Name: a, SQL: "update t set c = now();\n"}, Migration{Version: 2, Name: "0002_b.up.sql", SQL: "select 1;\n"}
	baseline := func(version int, sql string) Migration {
		return Migration{Version: version, Name: fmt.Sprintf("%04d_baseline.up.sql", version), SQL: sql, Baseline: &Baseline{Covers: []Covered{{Version: 1}, {Version: 2}}}}
	}
	for _, row := range []struct {
		name       string
		migrations []Migration
		columns    []TableColumn
		want       map[TableColumn][]ColumnSource
		wantErr    string
	}{
		{
			name: "an insert's values write each listed column at its position",
			migrations: file("create table t (a int, b text, c timestamptz);\n" +
				"insert into t (a, b, c)\n" +
				"values (1, 'x', now()),\n" +
				"  (2, 'y', 'epoch');\n"),
			columns: []TableColumn{tc("t", "b"), tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "b"): {
					{File: a, Line: 3, Text: "values (1, 'x', now()),"},
					{File: a, Line: 4, Text: "(2, 'y', 'epoch');"},
				},
				tc("t", "c"): {
					{File: a, Line: 3, Text: "values (1, 'x', now()),", Calls: []string{"now"}},
					{File: a, Line: 4, Text: "(2, 'y', 'epoch');"},
				},
			},
		},
		{
			name: "an insert's select writes its target at the column's position",
			migrations: file("insert into t (a, c)\n" +
				"select h.a,\n" +
				"  coalesce(h.at, statement_timestamp())\n" +
				"from h;\n"),
			columns: []TableColumn{tc("t", "a"), tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "a"): {{File: a, Line: 2, Text: "select h.a,"}},
				tc("t", "c"): {{File: a, Line: 3, Text: "coalesce(h.at, statement_timestamp())", Calls: []string{"statement_timestamp"}}},
			},
		},
		{
			name: "each branch of a union writes the column",
			migrations: file("insert into t (a, c)\n" +
				"select 1, now()\n" +
				"union all\n" +
				"select 2, transaction_timestamp();\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {
					{File: a, Line: 2, Text: "select 1, now()", Calls: []string{"now"}},
					{File: a, Line: 4, Text: "select 2, transaction_timestamp();", Calls: []string{"transaction_timestamp"}},
				},
			},
		},
		{
			name: "a call inside a case expression",
			migrations: file("insert into t (c)\n" +
				"select case when not h.s then now() end from h;\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 2, Text: "select case when not h.s then now() end from h;", Calls: []string{"now"}}},
			},
		},
		{
			name: "an expression's line is that of its first token, not of its operator",
			migrations: file("update t set c =\n" +
				"  'epoch'::timestamptz\n" +
				"  + interval '1 day';\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 2, Text: "'epoch'::timestamptz"}},
			},
		},
		{
			name:       "an update's set",
			migrations: file("update priority_members_fill set migration_xid = pg_current_xact_id();\n"),
			columns:    []TableColumn{tc("priority_members_fill", "migration_xid")},
			want: map[TableColumn][]ColumnSource{
				tc("priority_members_fill", "migration_xid"): {{File: a, Line: 1, Text: "update priority_members_fill set migration_xid = pg_current_xact_id();", Calls: []string{"pg_current_xact_id"}}},
			},
		},
		{
			name: "a sql value function is named by its keyword",
			migrations: file("update t set a = 1, c = current_timestamp;\n" +
				"UPDATE T SET C = LOCALTIMESTAMP(3);\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {
					{File: a, Line: 1, Text: "update t set a = 1, c = current_timestamp;", Calls: []string{"current_timestamp"}},
					{File: a, Line: 2, Text: "UPDATE T SET C = LOCALTIMESTAMP(3);", Calls: []string{"localtimestamp"}},
				},
			},
		},
		{
			name: "each call of the expression once, in the order the text holds them",
			migrations: file("update t set c = greatest(clock_timestamp(), now(),\n" +
				"  (select max(pg_catalog.now()) from h), clock_timestamp());\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 1, Text: "update t set c = greatest(clock_timestamp(), now(),", Calls: []string{"clock_timestamp", "now", "max"}}},
			},
		},
		{
			name: "a create table default",
			migrations: file("create table t (\n" +
				"  a int,\n" +
				"  c timestamptz not null default now()\n" +
				");\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 3, Text: "c timestamptz not null default now()", Calls: []string{"now"}}},
			},
		},
		{
			name: "an alter column's set default",
			migrations: file("alter table t alter column c set default clock_timestamp();\n" +
				"alter table t alter column c drop default;\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 1, Text: "alter table t alter column c set default clock_timestamp();", Calls: []string{"clock_timestamp"}}},
			},
		},
		{
			name:       "an added column's default",
			migrations: file("alter table t add column a int, add column d timestamptz default statement_timestamp();\n"),
			columns:    []TableColumn{tc("t", "d")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "d"): {{File: a, Line: 1, Text: "alter table t add column a int, add column d timestamptz default statement_timestamp();", Calls: []string{"statement_timestamp"}}},
			},
		},
		{
			name:       "a generated column's expression",
			migrations: file("alter table t add column e text generated always as (md5(a::text)) stored;\n"),
			columns:    []TableColumn{tc("t", "e")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "e"): {{File: a, Line: 1, Text: "alter table t add column e text generated always as (md5(a::text)) stored;", Calls: []string{"md5"}}},
			},
		},
		{
			name:       "an alter column type's USING expression",
			migrations: file("alter table t alter column c type timestamptz using to_timestamp(a);\n"),
			columns:    []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 1, Text: "alter table t alter column c type timestamptz using to_timestamp(a);", Calls: []string{"to_timestamp"}}},
			},
		},
		{
			name: "every value of an insert with no column list writes every listed column",
			migrations: file("insert into t values (1,\n" +
				"  now());\n"),
			columns: []TableColumn{tc("t", "a"), tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "a"): {
					{File: a, Line: 1, Text: "insert into t values (1,"},
					{File: a, Line: 2, Text: "now());", Calls: []string{"now"}},
				},
				tc("t", "c"): {
					{File: a, Line: 1, Text: "insert into t values (1,"},
					{File: a, Line: 2, Text: "now());", Calls: []string{"now"}},
				},
			},
		},
		{
			name: "an upsert's update sets the column",
			migrations: file("insert into t (a, c) values (1, now())\n" +
				"on conflict (a) do update set c = clock_timestamp();\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {
					{File: a, Line: 1, Text: "insert into t (a, c) values (1, now())", Calls: []string{"now"}},
					{File: a, Line: 2, Text: "on conflict (a) do update set c = clock_timestamp();", Calls: []string{"clock_timestamp"}},
				},
			},
		},
		{
			name: "a set of several columns writes each its own expression",
			migrations: file("update t set (a, c) = (1, now());\n" +
				"update t set (c, a) = (select clock_timestamp(), 2);\n"),
			columns: []TableColumn{tc("t", "a"), tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "a"): {
					{File: a, Line: 1, Text: "update t set (a, c) = (1, now());"},
					{File: a, Line: 2, Text: "update t set (c, a) = (select clock_timestamp(), 2);"},
				},
				tc("t", "c"): {
					{File: a, Line: 1, Text: "update t set (a, c) = (1, now());", Calls: []string{"now"}},
					{File: a, Line: 2, Text: "update t set (c, a) = (select clock_timestamp(), 2);", Calls: []string{"clock_timestamp"}},
				},
			},
		},
		{
			name:       "an insert inside a with clause",
			migrations: file("with moved as (insert into t (c) values (now()) returning a) select count(*) from moved;\n"),
			columns:    []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 1, Text: "with moved as (insert into t (c) values (now()) returning a) select count(*) from moved;", Calls: []string{"now"}}},
			},
		},
		{
			name: "a call inside a function's body or a do block is no place",
			migrations: file("create function f() returns void language sql as $$\n" +
				"  update t set c = now();\n" +
				"$$;\n" +
				"do $$\n" +
				"begin\n" +
				"  update t set c = now();\n" +
				"end\n" +
				"$$;\n"),
			columns: []TableColumn{tc("t", "c")},
			want:    map[TableColumn][]ColumnSource{},
		},
		{
			name: "the sources follow the migrations' order, each naming its file",
			migrations: []Migration{
				{Version: 1, Name: "0001_a.up.sql", SQL: "create table t (c timestamptz default now());\n"},
				{Version: 2, Name: "0002_b.up.sql", SQL: "-- the second\nupdate t set c = clock_timestamp();\n"},
			},
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {
					{File: "0001_a.up.sql", Line: 1, Text: "create table t (c timestamptz default now());", Calls: []string{"now"}},
					{File: "0002_b.up.sql", Line: 2, Text: "update t set c = clock_timestamp();", Calls: []string{"clock_timestamp"}},
				},
			},
		},
		{
			name: "two columns of two tables from one call",
			migrations: file("insert into graph_nodes (kind, made_at) values ('a', now());\n" +
				"update public.priority_members_fill set migration_xid = pg_current_xact_id();\n"),
			columns: []TableColumn{tc("graph_nodes", "made_at"), tc("priority_members_fill", "migration_xid")},
			want: map[TableColumn][]ColumnSource{
				tc("graph_nodes", "made_at"):                 {{File: a, Line: 1, Text: "insert into graph_nodes (kind, made_at) values ('a', now());", Calls: []string{"now"}}},
				tc("priority_members_fill", "migration_xid"): {{File: a, Line: 2, Text: "update public.priority_members_fill set migration_xid = pg_current_xact_id();", Calls: []string{"pg_current_xact_id"}}},
			},
		},
		{
			name: "a table of another schema is not a listed table",
			migrations: file("update other.t set c = now();\n" +
				"update public.t set c = clock_timestamp();\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 2, Text: "update public.t set c = clock_timestamp();", Calls: []string{"clock_timestamp"}}},
			},
		},
		{
			name:       "a baseline is no source",
			migrations: []Migration{{Version: 1, Name: a, SQL: "update t set c = now();\n", Baseline: &Baseline{}}},
			columns:    []TableColumn{tc("t", "c")},
			want:       map[TableColumn][]ColumnSource{},
		},
		{
			name:       "a baseline whose every file the set holds is no source",
			migrations: []Migration{writes, leaves, baseline(3, "update t set c = clock_timestamp();\n")},
			columns:    []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 1, Text: "update t set c = now();", Calls: []string{"now"}}},
			},
		},
		{
			name:       "a baseline is a source where the set lacks a file that it covers",
			migrations: []Migration{leaves, baseline(3, "create table t (a int, c timestamptz);\nupdate t set c = clock_timestamp();\n")},
			columns:    []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: "0003_baseline.up.sql", Line: 2, Text: "update t set c = clock_timestamp();", Calls: []string{"clock_timestamp"}}},
			},
		},
		{
			name:       "the values that a baseline inserts are frozen and no source",
			migrations: []Migration{leaves, baseline(3, "insert into t (a, c) values (1, '2000-01-01');\nupdate t set c = clock_timestamp();\n")},
			columns:    []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: "0003_baseline.up.sql", Line: 2, Text: "update t set c = clock_timestamp();", Calls: []string{"clock_timestamp"}}},
			},
		},
		{
			name: "a default in a baseline, and a newer file inserts a row without the column",
			migrations: []Migration{
				baseline(3, "create table t (\n  a int,\n  c timestamptz default now()\n);\n"),
				{Version: 4, Name: "0004_d.up.sql", SQL: "insert into t (a) values (1);\n"},
			},
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: "0003_baseline.up.sql", Line: 3, Text: "c timestamptz default now()", Calls: []string{"now"}}},
			},
		},
		{
			name:       "an older baseline is no source",
			migrations: []Migration{baseline(3, "update t set c = now();\n"), baseline(4, "update t set c = clock_timestamp();\n")},
			columns:    []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: "0004_baseline.up.sql", Line: 1, Text: "update t set c = clock_timestamp();", Calls: []string{"clock_timestamp"}}},
			},
		},
		{
			name: "a statement the parser refuses on a table no listed column is of is not parsed",
			migrations: file("alter table other frobnicate;\n" +
				"update t set c = now();\n"),
			columns: []TableColumn{tc("t", "c")},
			want: map[TableColumn][]ColumnSource{
				tc("t", "c"): {{File: a, Line: 2, Text: "update t set c = now();", Calls: []string{"now"}}},
			},
		},
		{
			name: "a statement the parser refuses on a listed table is an error naming its file and line",
			migrations: file("update t set c = now();\n" +
				"\n" +
				"alter table t frobnicate;\n"),
			columns: []TableColumn{tc("t", "c")},
			wantErr: "migration 0001_a.up.sql line 3",
		},
		{
			name: "a select whose targets no position can match is an error naming its file and line",
			migrations: file("update t set c = now();\n" +
				"insert into t (a, c)\n" +
				"select * from h;\n"),
			columns: []TableColumn{tc("t", "c")},
			wantErr: "migration 0001_a.up.sql line 2",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := ColumnSources(row.migrations, row.columns)
			if row.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantErr) {
					t.Fatalf("ColumnSources = %#v, %v; want an error naming %q", got, err, row.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ColumnSources: %v", err)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("ColumnSources =\n%#v\nwant\n%#v", got, row.want)
			}
		})
	}
}
