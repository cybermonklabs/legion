package main

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A plain SQL alternative must not hide another format that builds a relation name at run time.
// The selector must keep tables unnamed by the source when any alternative leaves that name unresolved.
func TestFoldedFormatAlternativesKeepEveryPotentiallyUsedTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, testdb.DatabaseOn(t, serverURL(t), "", "format_alternatives"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, "create table format_used (id bigint); create table format_hidden (id bigint)"); err != nil {
		t.Fatal(err)
	}
	cat, err := readCatalog(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	const migration = "alter table format_used add column changed text; alter table format_hidden add column changed text;"
	statements, err := pgmigrate.StatementLocks(ctx, conn, migration, pgmigrate.LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	census, err := pgmigrate.CensusTables(ctx, conn, migration)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, code string
		unresolved bool
	}{
		{"runtime_table", `func formatted(table string) string { const query = "select count(*) from %s"; return fmt.Sprintf(query, table) }`, true},
		{"qualified_runtime_table", `func formatted(table string) string { const query = "select count(*) from public.%s"; return fmt.Sprintf(query, table) }`, true},
		{"embedded_constant_part", `func formatted() string { const query = "select count(*) from public.format_%s"; return fmt.Sprintf(query, "used") }`, true},
		{"continuing_constant_part", `func formatted() string { const query = "select count(*) from public.%s_used"; return fmt.Sprintf(query, "format") }`, true},
		{"whole_constant_table", `func formatted() string { const query = "select count(*) from public.%s"; return fmt.Sprintf(query, "format_used") }`, false},
		{"runtime_value", `func formatted(id int64) string { const query = "select count(*) from format_used where id = %d"; return fmt.Sprintf(query, id) }`, false},
		{"parameter_shadows_constant", `const table = "format_used"; func formatted(table string) string { return fmt.Sprintf("select count(*) from %s", table) }`, true},
		{"variable_shadows_constant", `const table = "format_used"; func formatted(input string) string { table := input; return fmt.Sprintf("select count(*) from %s", table) }`, true},
		{"field_shares_a_constant_name", `const Table = "format_used"; func formatted(row struct{ Table string }) string { return fmt.Sprintf("select count(*) from %s", row.Table) }`, true},
		{"nested_constant", `func formatted() string { const table = "format_used"; { const table = "format_" + "used"; return fmt.Sprintf("select count(*) from %s", table) } }`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := releaseSource{Words: map[string]bool{}}
			code := "package release\nimport \"fmt\"\nfunc plain() string { const query = \"select 1\"; return query }\nconst used = \"select from format_used\"\n" + row.code
			source.readGo([]string{"release.go"}, [][]byte{[]byte(code)})
			use, err := readReleaseUse(ctx, conn, cat, source)
			if err != nil {
				t.Fatal(err)
			}
			if use.all() != row.unresolved {
				t.Errorf("unresolved release reach = %t, want %t: %v", use.all(), row.unresolved, use.Reasons)
			}
			selected := selectRelations(statements, census, nil, cat, use)
			var kept []string
			for _, relation := range selected.Kept {
				kept = append(kept, relation.Info.Name)
			}
			want := []string{"format_used"}
			if row.unresolved {
				want = []string{"format_hidden", "format_used"}
			}
			if !slices.Equal(kept, want) {
				t.Errorf("kept %v, want %v", kept, want)
			}
		})
	}
}
