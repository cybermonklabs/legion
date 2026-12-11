package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// selectorSchema is the fixture release's migration: tables the release's code names directly
// (alpha), through a view (beta_view over beta), through a function it calls (gamma_count over
// gamma) and through a trigger of a table it writes (delta's, which writes epsilon); a table only
// the head's code names (zeta); and one no code names (omega).
const selectorSchema = `create table alpha (id bigint primary key);
create table beta (id bigint primary key);
create view beta_view as select id from beta;
create table gamma (id bigint primary key);
create function gamma_count() returns bigint language sql stable as $$ select count(*) from gamma $$;
create table delta (id bigint primary key);
create table epsilon (delta_id bigint);
create function delta_audit() returns trigger language plpgsql as $$ begin insert into epsilon (delta_id) values (new.id); return new; end $$;
create trigger delta_audit after insert on delta for each row execute function delta_audit();
create table zeta (id bigint primary key);
create table omega (id bigint primary key);
`

// dynamicSchema is a later release's migration: a function whose body names its relation in
// dynamic SQL, which no reader can resolve.
const dynamicSchema = `create function dyn_exec() returns void language plpgsql as $$ begin execute 'delete from ' || 'omega'; end $$;
`

// picksSchema is another later release's migration: two overloads of pick, a namesake in the
// schema other, and a function whose one quoted name, "other.pick", is spelled as that namesake is,
// each reading a table of its own.
const picksSchema = `create table pick_one (id bigint);
create table pick_two (id bigint);
create table pick_three (id bigint);
create table pick_four (id bigint);
create table pick_five (id bigint);
create schema other;
create function pick(bigint) returns bigint language sql stable as $$ select count(*) from pick_one $$;
create function pick(text) returns bigint language sql stable as $$ select count(*) from pick_two $$;
create function "other.pick"() returns bigint language sql stable as $$ select count(*) from pick_five $$;
create function other.pick() returns bigint language sql stable as $$ select count(*) from pick_three $$;
`

// laterSchema is what the database holds beside the releases' tables: a table the release's Go
// names only by folding two constants (split_name), tables SQL must quote, pick(text) as the base
// changed it after the release, to read pick_four, and no "other.pick", which the base dropped, so
// only the release's own definition reaches pick_five.
const laterSchema = `create table split_name (id bigint primary key);
create table "with.dot" (id bigint primary key);
create table "Mixed Case" (id bigint primary key);
create table "quo""te" (id bigint primary key);
create table a$b (id bigint primary key);
create table a (id bigint);
create table b (id bigint);
create table aa$b (id bigint);
create table a$bb (id bigint);
create table dollar_function_table (id bigint);
create table dollar_unmatched_function_table (id bigint);
create function f$n() returns bigint language sql stable as $$ select count(*) from dollar_function_table $$;
create function f() returns bigint language sql stable as $$ select count(*) from dollar_unmatched_function_table $$;
create function n() returns bigint language sql stable as $$ select count(*) from dollar_unmatched_function_table $$;
` + picksSchema + `create or replace function pick(text) returns bigint language sql stable as $$ select count(*) from pick_four $$;
drop function "other.pick"();
`

// dependentSchema is what the database holds for a release's reach through relations no
// statement names: a column default that calls a function which writes another table, and the
// partitions of a partitioned table, which a read or a write of the parent locks.
const dependentSchema = `create table default_target (id bigint);
create function default_fill() returns bigint language plpgsql as $$ begin insert into default_target (id) values (1); return 1; end $$;
create table default_source (id bigint default default_fill());
create table event_root (id bigint) partition by range (id);
create table event_lo partition of event_root for values from (0) to (10);
create table event_hi partition of event_root for values from (10) to (20);
`

// The selector keeps the existing relations a migration touches that the newest release's code
// reaches, read from the release's commit and not the head's: a relation only the release names is
// kept and one only the head names is not; a view, a called function, a write's trigger, a column
// default's function and a partitioned table's partitions carry the release's reach to their
// tables; a name the release's Go spells across constants is read
// folded, and a quoted name with a dot, a space or a quote is read whole; every overload and
// schema's namesake of a function the release calls is followed, by the release's definitions and
// by the base's bodies, which can differ, and a quoted function name with a dot stays apart from a
// schema's function of that spelling; dynamic SQL in the release's reach, in a function body or
// built by its Go around a relation's name, after its schema too, and a constant whose values the
// reader cannot list, keep every existing table; and a relation the migration creates is never kept.
func TestTheSelectorKeepsTouchedRelationsTheReleaseUses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newFixtureRepo(t)
	code := "packages/envoy/internal/dispatch/api/reads.go"
	const shared = "\treadBeta = `select id from beta_view`\n\tcountGamma = \"select gamma_count()\"\n\twriteDelta = \"insert into delta (id) values ($1)\"\n)\n"
	release := r.change("the release", files(
		migration("1_schema.up.sql"), selectorSchema,
		code, "package api\n\nconst (\n\treadAlpha = \"select id from alpha where id = $1\"\n"+shared,
		"packages/envoy/internal/dispatch/api/reads_test.go", "package api\n\nconst testOmega = \"select * from omega\"\n",
	))
	dynamic := r.change("a release with dynamic SQL", files(
		migration("2_dynamic.up.sql"), dynamicSchema,
		"packages/envoy/internal/dispatch/api/dynamic.go", "package api\n\nconst prune = \"select dyn_exec()\"\n",
	))
	head := r.change("the head", files(
		code, "package api\n\nconst (\n\treadZeta = \"select id from zeta\"\n"+shared,
	))
	// Each later release branches from the release, so only its own change tells it apart.
	later := func(branch, message string, changed map[string]string) string {
		r.git("checkout", "--quiet", "-b", branch, release)
		return r.change(message, changed)
	}
	built := later("built", "a release whose Go folds a table's name from two constants", files(
		"packages/envoy/internal/dispatch/api/built.go", "package api\n\nconst splitPrefix = \"select id from split_\"\n\nconst splitRead = splitPrefix + \"name\"\n\nfunc byID(id string) string { return \"select id from alpha where id = \" + id }\n",
	))
	concatenated := later("concatenated", "a release whose Go appends a relation's name to SQL", files(
		"packages/envoy/internal/dispatch/api/prune.go", "package api\n\nfunc prune(table string) string { return \"delete from \" + table }\n",
	))
	formatted := later("formatted", "a release whose Go formats a relation's name into SQL", files(
		"packages/envoy/internal/dispatch/api/count.go", "package api\n\nimport \"fmt\"\n\nfunc count(table string) string { return fmt.Sprintf(\"select count(*) from %s\", table) }\n",
	))
	quoted := later("quoted", "a release whose SQL quotes its tables' names", files(
		"packages/envoy/internal/dispatch/api/quoted.go", "package api\n\nconst quoted = `select a.id from \"with.dot\" a join \"Mixed Case\" b using (id) join \"quo\"\"te\" c using (id)`\n",
	))
	dollar := later("dollar", "a release whose SQL uses dollar-named identifiers", files(
		"packages/envoy/internal/dispatch/api/dollar.go", "package api\n\nconst dollar = `select id, f$n() from a$b`\n",
	))
	picks := later("picks", "a release that calls each pick", files(
		migration("3_picks.up.sql"), picksSchema,
		migration("4_pick_integer.up.sql"), "create function pick(integer) returns bigint language sql stable as $$ select count(*) from pick_one $$;\ndrop function pick(integer);\n",
		"packages/envoy/internal/dispatch/api/picks.go", "package api\n\nconst picks = `select pick($1::bigint), pick($2::text), other.pick(), \"other.pick\"()`\n",
	))
	// Nine build-specific files give cross-file package constants 81 possible texts, more than
	// the reader lists. Function-local constants do not form alternatives across scopes.
	overflowFiles := files(
		"packages/envoy/internal/dispatch/api/overflow.go", "package api\nfunc overflowRead() string { return \"select \" + column + \" from \" + table }\n",
	)
	for i := range 9 {
		overflowFiles[fmt.Sprintf("packages/envoy/internal/dispatch/api/overflow_%d.go", i)] =
			fmt.Sprintf("//go:build variant%d\n\npackage api\nconst column, table = \"c_%d\", \"overflow_%d\"\n", i, i, i)
	}
	overflow := later("overflow", "a release whose Go folds more texts than the reader lists", overflowFiles)
	qualified := later("qualified", "a release whose Go formats a relation's name into SQL after its schema", files(
		"packages/envoy/internal/dispatch/api/count_public.go", "package api\n\nimport \"fmt\"\n\nfunc countPublic(table string) string { return fmt.Sprintf(\"select count(*) from public.%s\", table) }\n",
	))
	defaulted := later("defaulted", "a release that inserts a row whose column default writes another table", files(
		"packages/envoy/internal/dispatch/api/defaulted.go", "package api\n\nconst defaulted = \"insert into default_source default values\"\n",
	))
	partitioned := later("partitioned", "a release that reads a partitioned table", files(
		"packages/envoy/internal/dispatch/api/partitioned.go", "package api\n\nconst partitioned = \"select id from event_root\"\n",
	))
	atRelease, err := readReleaseSource(ctx, r.dir, release)
	if err != nil {
		t.Fatal(err)
	}
	atHead, err := readReleaseSource(ctx, r.dir, head)
	if err != nil {
		t.Fatal(err)
	}
	if !atRelease.Words["alpha"] || atRelease.Words["zeta"] || !atHead.Words["zeta"] || atHead.Words["alpha"] || atRelease.Words["omega"] {
		t.Fatalf("the release's code names alpha %t and zeta %t, the head's alpha %t and zeta %t, and the release's test file omega %t; want only the release to name alpha, only the head zeta, and no test file read",
			atRelease.Words["alpha"], atRelease.Words["zeta"], atHead.Words["alpha"], atHead.Words["zeta"], atRelease.Words["omega"])
	}
	atDynamic, err := readReleaseSource(ctx, r.dir, dynamic)
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]releaseSource{}
	for name, commit := range map[string]string{"built": built, "concatenated": concatenated, "formatted": formatted, "quoted": quoted, "dollar": dollar, "picks": picks, "overflow": overflow, "qualified": qualified, "defaulted": defaulted, "partitioned": partitioned} {
		if sources[name], err = readReleaseSource(ctx, r.dir, commit); err != nil {
			t.Fatal(err)
		}
	}
	if !sources["built"].Words["split_name"] || len(sources["built"].Dynamic) > 0 {
		t.Errorf("the release's Go folds split_name %t, dynamic %v; want the folded name and no dynamic relation (byID appends a value, not a name)", sources["built"].Words["split_name"], sources["built"].Dynamic)
	}
	for _, name := range []string{"concatenated", "formatted", "overflow"} {
		if len(sources[name].Dynamic) == 0 {
			t.Errorf("the %s release's Go builds a relation's name the reader cannot resolve, and the reader found no such place", name)
		}
	}
	var pickDefinitions []string
	for _, f := range sources["picks"].Functions {
		if strings.HasSuffix(f.Name[len(f.Name)-1], "pick") {
			pickDefinitions = append(pickDefinitions, functionKey(f.Name)+"("+strings.Join(f.Arguments, ",")+")")
		}
	}
	slices.Sort(pickDefinitions)
	if want := []string{`"other.pick"()`, "other.pick()", "pick(pg_catalog.int8)", "pick(text)"}; !slices.Equal(pickDefinitions, want) {
		t.Errorf("the release leaves the definitions %v of pick, want %v: each overload, schema and quoted name apart, and pick(integer), defined and dropped, gone", pickDefinitions, want)
	}

	databaseURL := testdb.DatabaseOn(t, serverURL(t), "", "dml_selector")
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, selectorSchema+dynamicSchema+laterSchema+dependentSchema); err != nil {
		t.Fatal(err)
	}
	cat, err := readCatalog(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name          string
		source        releaseSource
		sql           string
		kept, created []string
		unresolved    bool
	}{
		{"release_only_reference", atRelease, "alter table alpha add column c text", []string{"alpha"}, nil, false},
		{"head_only_reference", atRelease, "alter table zeta add column c text", nil, nil, false},
		{"view", atRelease, "alter table beta add column c text", []string{"beta"}, nil, false},
		{"function", atRelease, "alter table gamma add column c text", []string{"gamma"}, nil, false},
		{"trigger", atRelease, "alter table epsilon add column c text", []string{"epsilon"}, nil, false},
		{"unused", atRelease, "alter table omega add column c text", nil, nil, false},
		{"dynamic_sql", atDynamic, "alter table omega add column c text", []string{"omega"}, nil, true},
		{"constant_folded_name", sources["built"], "alter table split_name add column c text", []string{"split_name"}, nil, false},
		{"dynamic_go_concatenation", sources["concatenated"], "alter table omega add column c text", []string{"omega"}, nil, true},
		{"dynamic_go_format", sources["formatted"], "alter table omega add column c text", []string{"omega"}, nil, true},
		{"constant_overflow", sources["overflow"], "alter table omega add column c text", []string{"omega"}, nil, true},
		{"dynamic_go_format_after_a_schema", sources["qualified"], "alter table omega add column c text", []string{"omega"}, nil, true},
		{"column_default_function", sources["defaulted"], "alter table default_target add column c text", []string{"default_target"}, nil, false},
		{"partitions_of_a_read_table", sources["partitioned"], "set local lock_timeout = '500ms';\nlock table event_lo, event_hi in share mode;", []string{"event_hi", "event_lo"}, nil, false},
		{"quoted_names", sources["quoted"], "alter table \"with.dot\" add column c text;\nalter table \"Mixed Case\" add column c text;\nalter table \"quo\"\"te\" add column c text;",
			[]string{`"Mixed Case"`, `"quo""te"`, `"with.dot"`}, nil, false},
		{"dollar_names_and_boundaries", sources["dollar"], "alter table a$b add column c text;\nalter table a add column c text;\nalter table b add column c text;\nalter table aa$b add column c text;\nalter table a$bb add column c text;\nalter table dollar_function_table add column c text;\nalter table dollar_unmatched_function_table add column c text;",
			[]string{`"a$b"`, "dollar_function_table"}, nil, false},
		{"function_overloads_and_schemas", sources["picks"], "alter table pick_one add column c text;\nalter table pick_two add column c text;\nalter table pick_three add column c text;\nalter table pick_four add column c text;\nalter table pick_five add column c text;",
			[]string{"pick_five", "pick_four", "pick_one", "pick_three", "pick_two"}, nil, false},
		{"created_relation", atRelease, "create table fresh (id bigint);\nalter table fresh add column c text;\ninsert into fresh (id) select id from alpha;",
			[]string{"alpha"}, []string{"fresh"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements, err := pgmigrate.StatementLocks(ctx, conn, row.sql, pgmigrate.LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			census, err := pgmigrate.CensusTables(ctx, conn, row.sql)
			if err != nil {
				t.Fatal(err)
			}
			use, err := readReleaseUse(ctx, conn, cat, row.source)
			if err != nil {
				t.Fatal(err)
			}
			selected := selectRelations(statements, census, nil, cat, use)
			var kept []string
			for _, k := range selected.Kept {
				kept = append(kept, k.Info.Name)
			}
			if !slices.Equal(kept, row.kept) {
				t.Errorf("kept %v, want %v\nselector inputs: %s\n%s", kept, row.kept, strings.Join(releaseUseLines(use), "\n"), strings.Join(selected.Lines, "\n"))
			}
			for _, name := range row.created {
				if !slices.Contains(selected.Created, name) {
					t.Errorf("created %v does not hold %s, which the migration creates", selected.Created, name)
				}
			}
			if row.unresolved != use.all() {
				t.Errorf("the release's reach is unresolved %t (%v), want %t", use.all(), use.Reasons, row.unresolved)
			}
			for _, name := range slices.Concat(kept, selected.Unused, selected.Created) {
				if !slices.ContainsFunc(selected.Lines, func(line string) bool {
					return strings.HasPrefix(line, "kept "+name+":") || strings.HasPrefix(line, "not kept "+name+":")
				}) {
					t.Errorf("the selector's log does not say whether it kept %s:\n%s", name, strings.Join(selected.Lines, "\n"))
				}
			}
		})
	}
}

// Folding follows lexical bindings, including bindings in the file that defines an imported
// constant. A runtime value never borrows a same-name constant from another scope or package.
func TestReleaseGoConstantsRespectLexicalBindings(t *testing.T) {
	t.Parallel()
	const apiDir = "packages/envoy/internal/dispatch/api/"
	const otherDir = "packages/envoy/internal/dispatch/other/"
	for _, row := range []struct {
		name      string
		code      []string
		dynamic   bool
		folded    string
		notFolded string
	}{
		{
			name: "parameter_shadows_package_constant",
			code: []string{`package api
const table = "alpha"
func query(table string) string { return fmt.Sprintf("select * from %s", table) }`},
			dynamic: true,
		},
		{
			name: "local_variable_shadows_constant_in_another_file",
			code: []string{`package api
func query(input string) string { table := input; return fmt.Sprintf("select * from %s", table) }`,
				`package api; const table = "alpha"`},
			dynamic: true,
		},
		{
			name: "nested_scope_shadows_local_constant",
			code: []string{`package api
func query(input string) string {
	const table = "alpha"
	if input != "" { table := input; return fmt.Sprintf("select * from %s", table) }
	return fmt.Sprintf("select * from %s", table)
}`},
			dynamic: true,
		},
		{
			name: "field_is_not_a_package_constant",
			code: []string{`package api
const Table = "alpha"
func query(row struct{ Table string }) string { return fmt.Sprintf("select * from %s", row.Table) }`},
			dynamic: true,
		},
		{
			name: "shadowed_import_alias",
			code: []string{`package api
import alias "github.com/sjawhar/envoy/internal/dispatch/other"
func query(alias struct{ Table string }) string { return fmt.Sprintf("select * from %s", alias.Table) }`,
				"", `package other; const Table = "alpha"`},
			dynamic: true,
		},
		{
			name: "function_local_constants_do_not_leak",
			code: []string{`package api
func query(table string) string { return fmt.Sprintf("select * from %s", table) }`,
				`package api
func another() { const table = "alpha"; _ = table }`},
			dynamic: true,
		},
		{
			name: "package_and_local_constants",
			code: []string{`package api
func query() string { const table = prefix + "table"; return fmt.Sprintf("select * from %s", table) }`,
				`package api; const prefix = "scoped_"`},
			folded: "scoped_table",
		},
		{
			name: "nested_constants_keep_their_bindings",
			code: []string{`package api
func query() string {
	const prefix = "outer_"
	{ const prefix = "inner_"; const table = prefix + "table"; _ = fmt.Sprintf("select * from %s", table) }
	const table = prefix + "table"
	return fmt.Sprintf("select * from %s", table)
}`},
			folded: "outer_table",
		},
		{
			name: "local_constant_does_not_join_a_namesake_in_another_file",
			code: []string{`package api
func query() string { const table = prefix + "table"; return fmt.Sprintf("select * from %s", table) }`,
				`package api
const prefix = "package_"
func another() { const prefix = "unrelated_"; _ = prefix }`},
			folded: "package_table", notFolded: "unrelated_table",
		},
		{
			name: "imported_constants_keep_the_defining_package",
			code: []string{`package api
import alias "github.com/sjawhar/envoy/internal/dispatch/other"
const prefix = "caller_"
func query() string { return "select * from " + alias.Table }`,
				"", `package differentlynamed
const prefix = "imported_"
const Table = prefix + "table"
func another() { const Table = "unrelated_"; _ = Table }`},
			folded: "imported_table", notFolded: "caller_table",
		},
		{
			name: "default_import_uses_the_package_name",
			code: []string{`package api
import "github.com/sjawhar/envoy/internal/dispatch/other"
func query() string { return fmt.Sprintf("select * from %s", differentlynamed.Table) }`,
				"", `package differentlynamed; const Table = "default_" + "table"`},
			folded: "default_table",
		},
		{
			name: "package_constant_alternatives_across_files",
			code: []string{`package api
func query() string { return "select * from " + prefix + "table" }`,
				`package api; const prefix = "first_"`, "",
				`package api; const prefix = "second_"`},
			folded: "second_table",
		},
		{
			name: "runtime_package_alternative_is_not_a_constant",
			code: []string{`package api
func query() string { return fmt.Sprintf("select * from %s", table) }`,
				`package api; const table = "alpha"`, "",
				`package api; var table string`},
			dynamic: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			paths := []string{apiDir + "query.go", apiDir + "constants.go", otherDir + "constants.go", apiDir + "alternative.go"}
			var texts [][]byte
			var included []string
			for i, code := range row.code {
				if code != "" {
					included = append(included, paths[i])
					texts = append(texts, []byte(code))
				}
			}
			source := releaseSource{Words: map[string]bool{}}
			source.readGo(included, texts)
			if got := len(source.Dynamic) != 0; got != row.dynamic {
				t.Errorf("unresolved relation = %t, want %t: %v", got, row.dynamic, source.Dynamic)
			}
			if row.folded != "" && !source.Words[row.folded] {
				t.Errorf("folded strings omit %q: %v", row.folded, source.Texts)
			}
			if row.notFolded != "" && source.Words[row.notFolded] {
				t.Errorf("folded strings include %q from another binding: %v", row.notFolded, source.Texts)
			}
		})
	}
}
