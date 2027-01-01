//go:build cgo

package main

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// TestReviewer19552Probe3 runs check with no record on one new migration per case, where the previous
// commit holds the store migrations below, at the head 6c6d9295 of cybermonklabs/legion#19552
// (probeSide "head") and at that head with publicNames cut down (probeSide "mutant": no name from
// CREATE SEQUENCE, CREATE INDEX, CREATE VIEW, CREATE DOMAIN, CREATE TABLE AS / MATERIALIZED VIEW,
// CREATE FOREIGN TABLE or CREATE TYPE AS RANGE, no SET SCHEMA, no rename of a type, and no DROP of a
// type). Predictions written by the reviewer 2027-01-01T03:28Z, before any run:
//
//	pass        check returns no error
//	R:<KIND>    check refuses and the statement's own finding "<KIND> sha256:<sum of its text>" follows it
//	E           check fails with "cannot parse previous migration"
//	U           check refuses with no such finding for the statement
//
// also, when set, must appear in the error on the head side. The last line always fails on purpose, so
// that bazel prints the whole table.
func TestReviewer19552Probe3(t *testing.T) {
	const dir = daemon + "/internal/store/migrations/"
	const previous = "create table claims (token text primary key, id serial);\n" +
		"create type claim_state as enum ('open');\n" +
		"create domain token_text as text;\n" +
		"create sequence design_marks;\n" +
		"create view claim_view as select token from claims;\n" +
		"create materialized view claim_mat as select token from claims;\n" +
		"create index claims_token_idx on claims (token);\n" +
		"create table \"Quoted\" (id integer);\n" +
		"create table public.qualified_t (id integer);\n" +
		"create temp table temp_only (id integer);\n" +
		"create schema side;\n" +
		"create table moved_out (id integer);\n" +
		"alter table moved_out set schema side;\n" +
		"create table side.moved_in (id integer);\n" +
		"alter table side.moved_in set schema public;\n" +
		"create table t_dropped_if_exists (id integer);\n" +
		"drop table if exists t_dropped_if_exists;\n" +
		"create table recreated (id integer);\n" +
		"drop table recreated;\n" +
		"create table recreated (id integer);\n" +
		"create type old_type as enum ('a');\n" +
		"alter type old_type rename to new_type;\n" +
		"create type dropped_type as enum ('a');\n" +
		"drop type dropped_type;\n" +
		"create table idx_host (id integer);\n" +
		"create index old_idx on idx_host (id);\n" +
		"alter index old_idx rename to new_idx;\n" +
		"create view v_old as select 1 as id;\n" +
		"alter view v_old rename to v_new;\n" +
		"create table side.side_only (id integer);\n" +
		"create table as_table as select 1 as id;\n" +
		"create type moved_type as enum ('a');\n" +
		"alter type moved_type set schema side;\n" +
		"create sequence seq_moved;\n" +
		"alter sequence seq_moved set schema side;\n" +
		"create table dropped_cascade_host (id integer);\n" +
		"create view dropped_cascade_view as select id from dropped_cascade_host;\n" +
		"drop table dropped_cascade_host cascade;\n" +
		"create table drop_host (id integer);\n" +
		"create index drop_host_idx on drop_host (id);\n" +
		"drop table drop_host;\n" +
		"create foreign table ft_probe (id integer) server probe_server;\n" +
		"create domain d_old as text;\n" +
		"alter domain d_old rename to d_new;\n" +
		"create type r_probe as range (subtype = int4);\n"
	standard := map[string]string{
		dir + "9_make.up.sql":                  "create table order_probe (id integer);\n",
		dir + "10_drop.up.sql":                 "drop table order_probe;\n",
		dir + "20260101000000_previous.up.sql": previous,
	}
	broken := maps.Clone(standard)
	broken[dir+"20260102000000_broken.up.sql"] = "create table oops (;\n"
	nested := maps.Clone(standard)
	nested[dir+"old/20250101000000_nested.up.sql"] = "create table nested_only (id integer);\n"
	type probe struct {
		name, sql, head, mutant, also string
		prev                          map[string]string
	}
	matched, mismatched := 0, 0
	for _, tc := range []probe{
		{"table over a view name", "create table if not exists claim_view (id integer);", "R:CREATE", "pass", takesName("claim_view"), nil},
		{"table over a materialized view name", "create table claim_mat (id integer);", "R:CREATE", "pass", takesName("claim_mat"), nil},
		{"table over an index name", "create table claims_token_idx (id integer);", "R:CREATE", "pass", takesName("claims_token_idx"), nil},
		{"table over a sequence name", "create table design_marks (id integer);", "R:CREATE", "pass", takesName("design_marks"), nil},
		{"enum over a domain name", "create type token_text as enum ('x');", "R:CREATE ENUM", "pass", takesName("token_text"), nil},
		{"quoted name, same case", `create table "Quoted" (id integer);`, "R:CREATE", "R:CREATE", takesName("Quoted"), nil},
		{"control: lower case of a quoted name", "create table quoted (id integer);", "pass", "pass", "", nil},
		{"table over a name created as public.x", "create table qualified_t (id integer);", "R:CREATE", "R:CREATE", takesName("qualified_t"), nil},
		{"control: name of a previous temporary table", "create table temp_only (id integer);", "pass", "pass", "", nil},
		{"control: name moved out of public", "create table moved_out (id integer);", "pass", "R:CREATE", "", nil},
		{"table over a name moved into public", "create table moved_in (id integer);", "R:CREATE", "pass", takesName("moved_in"), nil},
		{"control: name only in another schema", "create table side_only (id integer);", "pass", "pass", "", nil},
		{"control: name dropped with IF EXISTS", "create table t_dropped_if_exists (id integer);", "pass", "pass", "", nil},
		{"table over a name dropped then created again", "create table recreated (id integer);", "R:CREATE", "R:CREATE", takesName("recreated"), nil},
		{"enum over a renamed type's new name", "create type new_type as enum ('x');", "R:CREATE ENUM", "pass", takesName("new_type"), nil},
		{"control: enum of a renamed type's old name", "create type old_type as enum ('x');", "pass", "R:CREATE ENUM", "", nil},
		{"control: enum of a dropped type", "create type dropped_type as enum ('x');", "pass", "R:CREATE ENUM", "", nil},
		{"table over a renamed index's new name", "create table new_idx (id integer);", "R:CREATE", "R:CREATE", takesName("new_idx"), nil},
		{"control: table of a renamed index's old name", "create table old_idx (id integer);", "pass", "pass", "", nil},
		{"view over a renamed view's new name", "create view v_new as select 1 as id;", "R:VIEW", "R:VIEW", takesName("v_new"), nil},
		{"control: view of a renamed view's old name", "create view v_old as select 1 as id;", "pass", "pass", "", nil},
		{"table over a CREATE TABLE AS name", "create table as_table (id integer);", "R:CREATE", "pass", takesName("as_table"), nil},
		{"control: enum of a type moved out", "create type moved_type as enum ('x');", "pass", "R:CREATE ENUM", "", nil},
		{"control: table of a sequence moved out", "create table seq_moved (id integer);", "pass", "pass", "", nil},
		{"unlogged table over claims", "create unlogged table claims (token text);", "R:CREATE", "R:CREATE", takesName("claims"), nil},
		{"control: temporary view claims", "create temporary view claims as select 1 as id;", "pass", "pass", "", nil},
		{"upper-case unquoted CLAIMS folds to claims", "CREATE TABLE CLAIMS (token text);", "R:CREATE", "R:CREATE", takesName("claims"), nil},
		{"control: table pg_temp.claims", "create table pg_temp.claims (token text);", "pass", "pass", "", nil},
		{"enum over an index name, the stated over-refusal", "create type claims_token_idx as enum ('x');", "R:CREATE ENUM", "pass", takesName("claims_token_idx"), nil},
		{"CREATE OR REPLACE VIEW of a view name keeps both reasons", "create or replace view claim_view as select token from public.claims;", "R:VIEW", "R:VIEW", takesName("claim_view") + "; cannot classify migration statement", nil},
		{"name of a serial column's sequence is not tracked", "create table claims_id_seq (id integer);", "pass", "pass", "", nil},
		{"name of a primary key's index is not tracked", "create table claims_pkey (id integer);", "pass", "pass", "", nil},
		{"stale: a view that DROP CASCADE removed", "create view dropped_cascade_view as select 1 as id;", "R:VIEW", "pass", takesName("dropped_cascade_view"), nil},
		{"stale: an index dropped with its table", "create table drop_host_idx (id integer);", "R:CREATE", "pass", takesName("drop_host_idx"), nil},
		{"control: created in 9, dropped in 10 (numeric order)", "create table order_probe (id integer);", "pass", "pass", "", nil},
		{"composite type over a sequence name", "create type design_marks as (id integer);", "R:COMPOSITE TYPE", "pass", takesName("design_marks"), nil},
		{"table over an enum name", "create table claim_state (id integer);", "R:CREATE", "R:CREATE", takesName("claim_state"), nil},
		{"table over a foreign table name", "create table ft_probe (id integer);", "R:CREATE", "pass", takesName("ft_probe"), nil},
		{"enum over a renamed domain's new name", "create type d_new as enum ('x');", "R:CREATE ENUM", "pass", takesName("d_new"), nil},
		{"control: enum of a renamed domain's old name", "create type d_old as enum ('x');", "pass", "pass", "", nil},
		{"table over a range type name", "create table r_probe (id integer);", "R:CREATE", "pass", takesName("r_probe"), nil},
		{"control: a new name", "create table probe_rows (id integer);", "pass", "pass", "", nil},
		{"fails closed on a previous migration that does not parse", "create table probe_rows (id integer);", "E", "E", "cannot parse previous migration " + dir + "20260102000000_broken.up.sql", broken},
		{"control: a migration in a subdirectory is not read", "create table nested_only (id integer);", "pass", "pass", "", nested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := tc.prev
			if prev == nil {
				prev = standard
			}
			before := maps.Clone(claimsReader)
			maps.Copy(before, prev)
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
				} else if strings.Contains(text, "cannot parse previous migration") {
					got = "E"
				}
			}
			want := tc.head
			if probeSide == "mutant" {
				want = tc.mutant
			}
			verdict := "MATCH"
			if got != want || (probeSide == "head" && tc.also != "" && !strings.Contains(text, tc.also)) {
				verdict = "MISMATCH"
				mismatched++
			} else {
				matched++
			}
			if len(text) > 600 {
				text = text[:600] + "..."
			}
			t.Logf("PROBE side=%s %s | %s | want=%s got=%s | sql=%q | err=%q", probeSide, verdict, tc.name, want, got, tc.sql, text)
		})
	}
	t.Run("names of the shipped migrations", func(t *testing.T) {
		all, err := migrations.All()
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, m := range all {
			files[dir+m.Name] = m.SQL
		}
		start := time.Now()
		names, err := previousNames(files)
		took := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		sorted := slices.Sorted(maps.Keys(names))
		t.Logf("PROBE NAMES side=%s files=%d names=%d took=%s list=%s", probeSide, len(files), len(sorted), took, strings.Join(sorted, ","))
	})
	t.Errorf("PROBE SUMMARY side=%s matched=%d mismatched=%d (this line fails on purpose so that bazel prints the log)", probeSide, matched, mismatched)
}
