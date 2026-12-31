package main

import (
	"regexp"
	"strings"
	"testing"
)

// TestReviewer19552Probe runs check with no record on one migration statement per case, at main
// (probeSide "main") and at the head of cybermonklabs/legion#19552 (probeSide "head"). Each case
// holds the reviewer's prediction for each side, written before any run:
//
//	pass        check returns no error
//	R:<KIND>    check refuses and the statement's own finding "<KIND> sha256:<sum of its text>" follows it
//	U           check refuses with no such finding for the statement (no record can take it by kind+sum)
//
// The last line always fails on purpose, so that bazel prints the whole table.
func TestReviewer19552Probe(t *testing.T) {
	type probe struct{ name, sql, main, head, also string }
	matched, mismatched := 0, 0
	for _, tc := range []probe{
		{"create function in role schema", "create function legion.f() returns integer language sql as $$ select 1 $$;", "R:CREATE FUNCTION", "R:CREATE FUNCTION", ""},
		{"create procedure in role schema", "create procedure legion.p() language sql as $$ select 1 $$;", "R:CREATE FUNCTION", "R:CREATE FUNCTION", ""},
		{"create sequence in role schema", "create sequence legion.s;", "R:CREATE SEQ", "R:CREATE SEQ", ""},
		{"create domain in role schema", "create domain legion.d as text;", "R:CREATE DOMAIN", "R:CREATE DOMAIN", ""},
		{"create materialized view in role schema", "create materialized view legion.claims as select 'x'::text as token;", "R:CREATE TABLE AS", "R:CREATE TABLE AS", ""},
		{"create foreign table in role schema", "create foreign table legion.claims (token text) server probe_server;", "R:CREATE FOREIGN TABLE", "R:CREATE FOREIGN TABLE", ""},
		{"create table as in role schema", "create table legion.claims as select 'x'::text as token;", "R:CREATE TABLE AS", "R:CREATE TABLE AS", ""},
		{"select into in role schema", "select 'x'::text as token into legion.claims;", "R:SELECT", "R:SELECT", ""},
		{"alter table set schema", "alter table public.probe set schema legion;", "R:ALTER OBJECT SCHEMA", "R:ALTER OBJECT SCHEMA", ""},
		{"alter view set schema", "alter view public.probe_view set schema legion;", "R:ALTER OBJECT SCHEMA", "R:ALTER OBJECT SCHEMA", ""},
		{"alter type set schema", "alter type public.probe_state set schema legion;", "R:ALTER OBJECT SCHEMA", "R:ALTER OBJECT SCHEMA", ""},
		{"alter function set schema", "alter function public.probe_fn() set schema legion;", "R:ALTER OBJECT SCHEMA", "R:ALTER OBJECT SCHEMA", ""},
		{"alter sequence set schema", "alter sequence public.probe_seq set schema legion;", "R:ALTER OBJECT SCHEMA", "R:ALTER OBJECT SCHEMA", ""},
		{"alter schema rename", "alter schema probe rename to legion;", "R:RENAME", "R:RENAME", ""},
		{"alter role rename", "alter role probe rename to legion;", "R:RENAME", "R:RENAME", ""},
		{"create schema authorization", "create schema authorization legion;", "pass", "R:CREATE SCHEMA", ""},
		{"create schema with a view element", "create schema legion create view claims as select 'x'::text as token;", "R:CREATE SCHEMA", "R:CREATE SCHEMA", ""},
		{"create schema with a partition element", "create schema legion create table claims_part partition of public.claims for values in ('x');", "U", "U", "partition of"},
		{"create or replace view in role schema", "create or replace view legion.claims as select 'x'::text as token;", "R:VIEW", "R:VIEW", ""},
		{"alter role set search_path", "alter role legion set search_path = legion, public;", "U", "U", ""},
		{"alter database set search_path", "alter database legion set search_path = legion, public;", "U", "U", ""},
		{"set search_path", "set search_path = legion, public;", "U", "U", ""},
		{"set role", "set role legion;", "R:SET", "R:SET", ""},
		{"grant usage on schema", "grant usage on schema legion to legion;", "R:GRANT", "R:GRANT", ""},
		{"create role", "create role legion;", "R:CREATE ROLE", "R:CREATE ROLE", ""},
		{"create range type in role schema", "create type legion.probe_range as range (subtype = int4);", "R:CREATE RANGE", "R:CREATE RANGE", ""},
		{"create shell type in role schema", "create type legion.probe_base;", "R:DEFINE", "R:DEFINE", ""},
		{"create operator in role schema", "create operator legion.=== (leftarg = integer, rightarg = integer, function = int4eq);", "R:DEFINE", "R:DEFINE", ""},
		{"create aggregate in role schema", "create aggregate legion.probe_sum (integer) (sfunc = int4pl, stype = integer);", "R:DEFINE", "R:DEFINE", ""},
		{"create collation in role schema", "create collation legion.probe_c (locale = 'C');", "R:DEFINE", "R:DEFINE", ""},
		{"create text search configuration in role schema", "create text search configuration legion.probe_ts (copy = pg_catalog.english);", "R:DEFINE", "R:DEFINE", ""},
		{"create conversion in role schema", "create conversion legion.probe_conv for 'LATIN1' to 'UTF8' from iso8859_1_to_utf8;", "R:CREATE CONVERSION", "R:CREATE CONVERSION", ""},
		{"create statistics in role schema", "create statistics legion.probe_stats on token, issue from public.claims;", "R:CREATE STATS", "R:CREATE STATS", ""},
		{"create extension in role schema", "create extension if not exists pgcrypto schema legion;", "R:CREATE EXTENSION", "R:CREATE EXTENSION", ""},
		{"import foreign schema into role schema", "import foreign schema remote from server probe_server into legion;", "R:IMPORT FOREIGN SCHEMA", "R:IMPORT FOREIGN SCHEMA", ""},
		{"explain analyze create table as in role schema", "explain analyze create table legion.claims as select 'x'::text as token;", "R:EXPLAIN", "R:EXPLAIN", ""},
		{"rename a role-schema table to claims", "alter table legion.probe rename to claims;", "U", "U", "renames legion.probe to"},
		{"GAP? hash index named claims on a role-schema table", "create index claims on legion.probe using hash (token);", "pass", "pass", ""},
		{"btree index named claims on a role-schema table", "create index claims on legion.probe (token);", "U", "U", ""},
		{"GAP? serial column on a role-schema table makes a sequence there", "alter table legion.probe add column id serial;", "pass", "pass", ""},
		{"role-schema table with a foreign key keeps the FK refusal", "create table legion.probe (claim_token text references claims (token));", "U", "R:CREATE", "adds a FOREIGN KEY referencing public.claims"},
		{"table in pg_temp_3", "create table pg_temp_3.probe (id integer);", "pass", "R:CREATE", ""},
		{"table in quoted pg_temp", `create table "pg_temp".probe (id integer);`, "pass", "pass", ""},
		{"enum in pg_temp", "create type pg_temp.probe_e as enum ('a');", "pass", "pass", ""},
		{"view in quoted lower-case public", `create view "public".probe_v as select 1 as id;`, "pass", "pass", ""},
		{"view in upper-case unquoted PUBLIC", "create view PUBLIC.probe_v as select 1 as id;", "pass", "pass", ""},
		{"table with a catalog-qualified name", "create table probe_db.legion.claims (token text);", "pass", "R:CREATE", ""},
		{"unlogged table in role schema", "create unlogged table legion.claims (token text);", "pass", "R:CREATE", ""},
		{"typed table in role schema", "create table legion.claims of public.probe_row;", "pass", "R:CREATE", ""},
		{"partitioned parent in role schema", "create table legion.claims (token text) partition by list (token);", "pass", "R:CREATE", ""},
		{"recursive view in role schema", "create recursive view legion.claims (token) as select 'x'::text;", "pass", "R:VIEW", ""},
		{"view in quoted role schema", `create view "legion".claims as select 'x'::text as token;`, "pass", "R:VIEW", ""},
		{"upper-case unquoted role schema", "CREATE VIEW LEGION.CLAIMS AS SELECT 'x'::TEXT AS TOKEN;", "pass", "R:VIEW", ""},
		{"table in pg_catalog", "create table pg_catalog.claims (token text);", "pass", "R:CREATE", ""},
		{"view in information_schema", "create view information_schema.claims as select 'x'::text as token;", "pass", "R:VIEW", ""},
		{"enum in role schema", "create type legion.probe_state as enum ('ok');", "pass", "R:CREATE ENUM", ""},
		{"control: unqualified view", "create view probe_view as select 1 as id;", "pass", "pass", ""},
		{"control: unqualified table", "create table probe_new (id integer);", "pass", "pass", ""},
		{"control: unqualified temporary table", "create temporary table probe_tmp (id integer);", "pass", "pass", ""},
		{"control: comment on schema", "comment on schema legion is 'x';", "pass", "pass", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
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
				}
			}
			want := tc.main
			if probeSide == "head" {
				want = tc.head
			}
			verdict := "MATCH"
			if got != want || (tc.also != "" && !strings.Contains(text, tc.also)) {
				verdict = "MISMATCH"
				mismatched++
			} else {
				matched++
			}
			if len(text) > 700 {
				text = text[:700] + "..."
			}
			t.Logf("PROBE side=%s %s | %s | want=%s got=%s | sql=%q | err=%q", probeSide, verdict, tc.name, want, got, tc.sql, text)
		})
	}
	t.Errorf("PROBE SUMMARY side=%s matched=%d mismatched=%d (this line fails on purpose so that bazel prints the log)", probeSide, matched, mismatched)
}
