//go:build cgo

package main

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// TestReviewer20741Probe5 runs check with no record on one new migration per case, where the previous
// commit holds a claims table and the Go source below, at the head e06177dc of cybermonklabs/legion#20741.
// It probes which strings of the previous daemon's Go source runtimeNames reads. Predictions written by
// the reviewer at 2027-01-01T12:01Z (date -u), before any run:
//
//	pass        check returns no error
//	R:<KIND>    check refuses and the statement's own finding "<KIND> sha256:<sum of its text>" follows it
//	U           check refuses with no such finding for the statement
//	E           check fails with an error that holds also
//
// also, when set for R, must appear in the error. The last line always fails on purpose, so that bazel
// prints the whole table.
func TestReviewer20741Probe5(t *testing.T) {
	const dir = daemon + "/internal/store/migrations/"
	const probeGo = "package probe\n\n" +
		"import \"fmt\"\n\n" +
		"// Other is a constant that probe2 uses.\n" +
		"const Other = \"claims_cross\"\n\n" +
		"const Named = \"claims_named\"\n\n" +
		"const base = \"create index \"\n\n" +
		"const concatLit = \"create index \" + \"claims_concat on claims (token)\"\n\n" +
		"const concatNamed = base + Named + \" on claims (token)\"\n\n" +
		"var dynamicName = \"claims_var\"\n\n" +
		"var dynamic = \"create index \" + dynamicName + \" on claims (token)\"\n\n" +
		"var sprintf = fmt.Sprintf(\"create index %s on claims (token)\", \"claims_fmt\")\n\n" +
		"const dropFirst = \"drop index if exists claims_redo; create index claims_redo on claims (token)\"\n\n" +
		"const setFirst = \"set lock_timeout = '1s'; create index claims_set on claims (token)\"\n\n" +
		"const lockFirst = \"lock table claims in share mode; create table claims_lock (id integer)\"\n\n" +
		"const commented = \"-- rebuild\\ncreate index claims_comment on claims (token)\"\n\n" +
		"const spaced = \"\\n\\t  CREATE INDEX claims_spaced ON claims (token)\"\n\n" +
		"const template = \"create index claims_tpl on claims ({{.Column}})\"\n\n" +
		"const badTail = \"create table claims_badtail (id integer); select from where\"\n\n" +
		"const qualified = \"create table public.claims_pub (id integer)\"\n\n" +
		"const side = \"create table side.claims_side (id integer)\"\n\n" +
		"const temp = \"create temp table claims_tmp (id integer)\"\n\n" +
		"const pgtemp = \"create table pg_temp.claims_pgtemp (id integer)\"\n\n" +
		"const rename = \"alter index claims_old rename to claims_renamed\"\n\n" +
		"const move = \"alter table side.claims_moved set schema public\"\n\n" +
		"const doBlock = \"do $$ begin create index claims_do on claims (token); end $$\"\n\n" +
		"const unnamed = \"create index on claims (token)\"\n\n" +
		"const view = \"create or replace view claims_view as select token from claims\"\n\n" +
		"const enum = \"create type claims_state as enum ('a')\"\n\n" +
		"const ctas = \"create table claims_ctas as select 1 as id\"\n\n" +
		"const unique = \"create unique index concurrently if not exists claims_unique on claims (token)\"\n\n" +
		"func run(exec func(string)) {\n" +
		"\texec(\"create table claims_infunc (id integer)\")\n" +
		"\texec(fmt.Sprintf(\"create table %s (id integer)\", \"claims_infmt\"))\n" +
		"}\n"
	standard := map[string]string{
		dir + "20260101000000_previous.up.sql":         "create table claims (token text primary key);\n",
		daemon + "/internal/probe/probe.go":            probeGo,
		daemon + "/internal/probe/ignored.go":          "//go:build ignore\n\npackage main\n\nconst ignored = \"create table claims_ignored (id integer)\"\n",
		daemon + "/internal/probe/testdata/fixture.go": "package fixture\n\nconst fixture = \"create table claims_testdata (id integer)\"\n",
		daemon + "/internal/probe/probe_test.go":       "package probe\n\nconst inTest = \"create table claims_testfile (id integer)\"\n",
		daemon + "/internal/probe2/probe2.go":          "package probe2\n\nimport \"github.com/sjawhar/legion/daemon/internal/probe\"\n\nconst cross = \"create index \" + probe.Other + \" on claims (token)\"\n",
		daemon + "/internal/probe3/probe3.go":          "package probe3\n\nvar wrong int = \"text\"\n\nconst typeErr = \"create table claims_typeerr (id integer)\"\n",
		daemon + "/internal/probe4/schema.sql":         "create table claims_sqlfile (id integer);\n",
	}
	table := func(name string) string { return "create table " + name + " (id integer);" }
	type probe struct {
		name, sql, want, also string
		// extra replaces standard's Go files when set: nil keeps standard.
		extra map[string]string
	}
	matched, mismatched := 0, 0
	for _, tc := range []probe{
		{"constant + of literals", table("claims_concat"), "R:CREATE", takesName("claims_concat"), nil},
		{"constant + of named constants", table("claims_named"), "R:CREATE", takesName("claims_named"), nil},
		{"silent: var + with a var", table("claims_var"), "pass", "", nil},
		{"silent: fmt.Sprintf format", table("claims_fmt"), "pass", "", nil},
		{"silent: DROP first, CREATE second", table("claims_redo"), "pass", "", nil},
		{"silent: SET first, CREATE second", table("claims_set"), "pass", "", nil},
		{"silent: LOCK first, CREATE second", table("claims_lock"), "pass", "", nil},
		{"leading comment", table("claims_comment"), "R:CREATE", takesName("claims_comment"), nil},
		{"leading whitespace, upper case", table("claims_spaced"), "R:CREATE", takesName("claims_spaced"), nil},
		{"silent: CREATE with template placeholder does not parse", table("claims_tpl"), "pass", "", nil},
		{"silent: CREATE then a statement that does not parse", table("claims_badtail"), "pass", "", nil},
		{"public.-qualified create", table("claims_pub"), "R:CREATE", takesName("claims_pub"), nil},
		{"control: create in another schema", table("claims_side"), "pass", "", nil},
		{"control: temp table", table("claims_tmp"), "pass", "", nil},
		{"control: pg_temp table", table("claims_pgtemp"), "pass", "", nil},
		{"ALTER INDEX RENAME TO new name", table("claims_renamed"), "R:CREATE", takesName("claims_renamed"), nil},
		{"control: ALTER INDEX RENAME old name", table("claims_old"), "pass", "", nil},
		{"ALTER TABLE SET SCHEMA public", table("claims_moved"), "R:CREATE", takesName("claims_moved"), nil},
		{"silent: CREATE inside DO", table("claims_do"), "pass", "", nil},
		{"silent: name PostgreSQL chooses for an unnamed index", table("claims_token_idx"), "pass", "", nil},
		{"CREATE OR REPLACE VIEW", table("claims_view"), "R:CREATE", takesName("claims_view"), nil},
		{"CREATE TYPE enum", table("claims_state"), "R:CREATE", takesName("claims_state"), nil},
		{"CREATE TABLE AS", table("claims_ctas"), "R:CREATE", takesName("claims_ctas"), nil},
		{"CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS", table("claims_unique"), "R:CREATE", takesName("claims_unique"), nil},
		{"literal argument inside a function", table("claims_infunc"), "R:CREATE", takesName("claims_infunc"), nil},
		{"silent: fmt.Sprintf inside a function", table("claims_infmt"), "pass", "", nil},
		{"over-read: file with //go:build ignore", table("claims_ignored"), "R:CREATE", takesName("claims_ignored"), nil},
		{"over-read: Go file under testdata", table("claims_testdata"), "R:CREATE", takesName("claims_testdata"), nil},
		{"control: _test.go file", table("claims_testfile"), "pass", "", nil},
		{"silent: constant from another package (no importer)", table("claims_cross"), "pass", "", nil},
		{"package with a type error elsewhere", table("claims_typeerr"), "R:CREATE", takesName("claims_typeerr"), nil},
		{"control: .sql file beside the Go source", table("claims_sqlfile"), "pass", "", nil},
		{"control: a new name", table("probe_rows_new"), "pass", "", nil},
		{"a Go file that does not parse fails the check", table("probe_rows_new"), "E", "parse previous daemon source",
			map[string]string{daemon + "/internal/probe/probe.go": "package probe\n\nconst = \n"}},
		{"a testdata .go file that is not Go fails the check", table("probe_rows_new"), "E", "parse previous daemon source",
			map[string]string{daemon + "/internal/probe/testdata/notgo.go": "this is not Go\n", daemon + "/internal/probe/probe.go": "package probe\n"}},
		{"only a _test.go file fails the check", table("probe_rows_new"), "E", "found no Go source in the previous daemon",
			map[string]string{daemon + "/internal/probe/probe_test.go": "package probe\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]string{}
			if tc.extra == nil {
				maps.Copy(before, claimsReader)
				maps.Copy(before, standard)
			} else {
				before[dir+"20260101000000_previous.up.sql"] = standard[dir+"20260101000000_previous.up.sql"]
				maps.Copy(before, tc.extra)
			}
			gitRepository(t, before, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", false)
			got, text := "pass", ""
			if err != nil {
				text = err.Error()
				got = "U"
				own := regexp.MustCompile(regexp.QuoteMeta(tc.sql) + `\nrecord finding: ([A-Z ]+) sha256:` + fileSum(tc.sql))
				if m := own.FindStringSubmatch(text); m != nil {
					got = "R:" + m[1]
				} else if tc.want == "E" && strings.Contains(text, tc.also) {
					got = "E"
				}
			}
			verdict := "MATCH"
			if got != tc.want || (tc.also != "" && !strings.Contains(text, tc.also)) {
				verdict = "MISMATCH"
				mismatched++
			} else {
				matched++
			}
			if len(text) > 400 {
				text = text[:400] + "..."
			}
			t.Logf("PROBE side=%s %s | %s | want=%s got=%s | sql=%q | err=%q", probeSide, verdict, tc.name, tc.want, got, tc.sql, text)
		})
	}
	t.Errorf("PROBE SUMMARY side=%s matched=%d mismatched=%d (this line fails on purpose so that bazel prints the log)", probeSide, matched, mismatched)
}

// TestReviewer20741Census reads the daemon's Go source at HEAD of the repository that SCRATCH_REPO
// names, as check reads a previous release's, and prints each constant string that holds DDL shape
// anywhere (ddlShape), with whether runtimeNames reads it (namePrefix), whether it parses, and the names
// it gives in public. It prints the names runtimeNames reads, for comparison with the implementer's 6.
// Predictions (reviewer, 2027-01-01T12:01Z, before any run): names = the same 6 as the implementer
// (claims_architect, claims_release_stopped, commit_probe, legion_session_evidence, omp_session_files,
// omp_session_files_parts); the DROP strings of claim_indexes.go and the LOCK-first constant of
// store.go show as prefix=false (the control that the never-read class can fire); no constant with
// prefix=false or parse=err gives or holds a name in public that is not temporary.
func TestReviewer20741Census(t *testing.T) {
	repo := os.Getenv("SCRATCH_REPO")
	if repo == "" {
		t.Fatal("SCRATCH_REPO is not set")
	}
	t.Chdir(repo)
	sources, err := daemonSources("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	found, err := daemonStrings(sources)
	if err != nil {
		t.Fatal(err)
	}
	ddlShape := regexp.MustCompile(`(?is)\b(create|alter)\s+(or\s+replace\s+)?((temp|temporary|unlogged|unique|materialized|global|local|recursive|concurrently)\s+)*(table|index|view|type|sequence|domain|schema|extension|function|procedure|trigger|foreign|aggregate|operator|collation|rule|policy)\b`)
	shaped := 0
	for _, s := range found {
		if !ddlShape.MatchString(s.text) {
			continue
		}
		shaped++
		prefix := namePrefix.MatchString(s.text)
		parse := "ok"
		var given []string
		parsed, err := pgquery.Parse(s.text)
		if err != nil {
			parse = "err"
		} else {
			for _, statement := range parsed.GetStmts() {
				names := map[string]bool{}
				publicNames(statement.GetStmt(), names, map[[2]string]string{})
				given = append(given, slices.Sorted(maps.Keys(names))...)
			}
		}
		text := strings.Join(strings.Fields(s.text), " ")
		if len(text) > 160 {
			text = text[:160] + "..."
		}
		t.Logf("CENSUS at=%s prefix=%t parse=%s given=%s text=%q", s.at, prefix, parse, strings.Join(given, ","), text)
	}
	names, err := runtimeNames(sources)
	if err != nil {
		t.Fatal(err)
	}
	list := slices.Sorted(maps.Keys(names))
	t.Logf("CENSUS SUMMARY files=%d strings=%d shaped=%d names=%d list=%s", len(sources), len(found), shaped, len(list), strings.Join(list, ","))
}
