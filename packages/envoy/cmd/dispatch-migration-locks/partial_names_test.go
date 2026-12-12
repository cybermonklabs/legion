package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The release's reach is every existing table where its Go builds a relation's name from text the
// code makes at run time and text around it: a format's verb or a sum that completes a name SQL
// ends inside after its schema, a quoted name too, a name argument after a schema argument, and a
// constant argument that the format's text goes on from (%s_archive, %s%s) or completes. A format
// or a sum whose run-time text is a value, a constant argument that is the whole name, and a
// constant that ends inside a name only constants complete, resolve to the relation they name and
// leave the rest out.
func TestRunTimeTextThatCompletesARelationNameLeavesTheReleaseReachUnresolved(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, testdb.DatabaseOn(t, serverURL(t), "", "partial_names"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, "create table omega (id bigint primary key);\ncreate table outside (id bigint);\n"); err != nil {
		t.Fatal(err)
	}
	cat, err := readCatalog(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, code string
		unresolved bool
	}{
		{"qualified_partial_format", `func count(suffix string) string { return fmt.Sprintf("select count(*) from public.o%s", suffix) }`, true},
		{"qualified_partial_concatenation", `func count(suffix string) string { return "select count(*) from public.o" + suffix }`, true},
		{"qualified_partial_quoted_concatenation", `func count(suffix string) string { return "select count(*) from public.\"o" + suffix + "\"" }`, true},
		{"qualified_partial_constant_argument", `func count() string { return fmt.Sprintf("select count(*) from public.o%s", "mega") }`, true},
		{"constant_argument_the_name_goes_on_from", `func count() string { return fmt.Sprintf("select count(*) from public.%s_archive", "omega") }`, true},
		{"contiguous_constant_arguments", `func count() string { return fmt.Sprintf("select count(*) from public.%s%s", "ome", "ga") }`, true},
		{"name_argument_after_a_schema_argument", `func count(table string) string { return fmt.Sprintf("select count(*) from %s.%s", "public", table) }`, true},
		{"constant_argument_is_the_name", `func count() string { return fmt.Sprintf("select count(*) from public.%s where id = $1", "omega") }`, false},
		{"constant_schema_argument", `func count() string { return fmt.Sprintf("select count(*) from %s.omega", "public") }`, false},
		{"value_format", `func count(id int64) string { return fmt.Sprintf("select count(*) from public.omega where id = %d", id) }`, false},
		{"value_concatenation", `func count(id string) string { return "select count(*) from public.omega where id = " + id }`, false},
		{"constants_complete_the_name", "const countPrefix = \"select count(*) from public.o\"\n\nconst count = countPrefix + \"mega\"", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := releaseSource{Words: map[string]bool{}}
			source.readGo([]string{"packages/envoy/internal/dispatch/api/count.go"}, [][]byte{[]byte("package api\n\nimport \"fmt\"\n\n" + row.code + "\n")})
			use, err := readReleaseUse(ctx, conn, cat, source)
			if err != nil {
				t.Fatal(err)
			}
			if use.all() != row.unresolved {
				t.Fatalf("the release's reach is unresolved %t (%v), want %t", use.all(), use.Reasons, row.unresolved)
			}
			if row.unresolved {
				if !slices.ContainsFunc(use.Reasons, func(reason string) bool { return strings.Contains(reason, "SQL builds a relation's name at run time") }) {
					t.Errorf("the release's reach is unresolved for %v, want the relation's name built at run time among them", use.Reasons)
				}
				return
			}
			if !use.Reached["omega"] || use.Reached["outside"] {
				t.Errorf("the release reaches omega %t and outside %t, want omega alone", use.Reached["omega"], use.Reached["outside"])
			}
		})
	}
}
