package main

import (
	"strings"
	"testing"
)

// refusedAs is the text that check prints for a statement it refuses with a finding that a record can
// accept: the statement's text, then its kind and the SHA-256 of that text.
func refusedAs(kind, statement string) string {
	return statement + "\nrecord finding: " + kind + " sha256:" + fileSum(statement)
}

// TestAMigrationThatCreatesInASchemaOtherThanPublicRefusesWithNoRecord runs check with no record on
// a migration that creates a schema, or a relation or type in a schema other than public. The
// daemon's store code sets no search_path, so its sessions use PostgreSQL's default, "$user",
// public, and a deployment's connection string can put other schemas before public too. A schema
// named for the daemon's role comes before public, also when it already exists. A view, table or
// type in it then takes a name that the previous release's queries write without a schema, such as
// claims, from the one in public. So each CREATE SCHEMA refuses, whatever it names the schema, and so
// does each CREATE TABLE, VIEW or TYPE that names another schema than public or pg_temp, each with
// the finding of its kind and the SHA-256 of its text, which a record can list after an audit.
// pg_catalog comes first on every search path. A table or view in public, with or without the
// schema's name, cannot take a name from one there, and a temporary one is in the migration's own
// pg_temp, which no session of the previous release searches: each passes with no refusal.
func TestAMigrationThatCreatesInASchemaOtherThanPublicRefusesWithNoRecord(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		refused   [][2]string
	}{
		{"a schema named for the daemon's role", "create schema legion;", [][2]string{{"CREATE SCHEMA", "create schema legion;"}}},
		{"a schema named for a role by AUTHORIZATION", "create schema authorization legion;", [][2]string{{"CREATE SCHEMA", "create schema authorization legion;"}}},
		{"a schema named for the current role", "create schema authorization current_user;", [][2]string{{"CREATE SCHEMA", "create schema authorization current_user;"}}},
		{"a schema created only if it does not exist", "create schema if not exists legion;", [][2]string{{"CREATE SCHEMA", "create schema if not exists legion;"}}},
		{"a view in the new schema that takes the name claims", "create schema legion;\ncreate view legion.claims as select token from public.claims where false;",
			[][2]string{{"CREATE SCHEMA", "create schema legion;"}, {"VIEW", "create view legion.claims as select token from public.claims where false;"}}},
		{"a view in a role schema that already exists", "create view legion.claims as select token from public.claims where false;",
			[][2]string{{"VIEW", "create view legion.claims as select token from public.claims where false;"}}},
		{"a table in a role schema that already exists", "create table legion.claims (token text);", [][2]string{{"CREATE", "create table legion.claims (token text);"}}},
		{"a table created only if it does not exist in a role schema", "create table if not exists legion.claims (token text);", [][2]string{{"CREATE", "create table if not exists legion.claims (token text);"}}},
		{"an enum in a role schema", "create type legion.probe_state as enum ('ok');", [][2]string{{"CREATE ENUM", "create type legion.probe_state as enum ('ok');"}}},
		{"a composite type in a role schema", "create type legion.probe_row as (token text);", [][2]string{{"COMPOSITE TYPE", "create type legion.probe_row as (token text);"}}},
		{"a view in pg_catalog", "create view pg_catalog.claims as select token from public.claims where false;",
			[][2]string{{"VIEW", "create view pg_catalog.claims as select token from public.claims where false;"}}},
		{"a view in a quoted schema whose name differs from public only in case", `create view "Public".claims as select token from public.claims where false;`,
			[][2]string{{"VIEW", `create view "Public".claims as select token from public.claims where false;`}}},
		{"control: a table in public", "create table probe_new (id integer);", nil},
		{"control: a view in public", "create view probe_view as select 1 as id;", nil},
		{"control: a table that names public", "create table public.probe_new (id integer);", nil},
		{"control: a view that names public", "create view public.probe_view as select 1 as id;", nil},
		{"control: an enum and a composite type that name public", "create type public.probe_state as enum ('ok');\ncreate type public.probe_row as (token text);", nil},
		{"control: a temporary table that names pg_temp", "create temporary table pg_temp.probe_rows (id integer);", nil},
		{"control: a temporary view", "create temp view probe_view as select 1 as id;", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", false)
			if len(tc.refused) == 0 {
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
				return
			}
			for _, refused := range tc.refused {
				if want := refusedAs(refused[0], refused[1]); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("check = %v with output %q, want a refusal of %q", err, out.String(), want)
				}
			}
		})
	}
}

// TestARecordAcceptsOnlyTheStatementsItLists runs check under a record of the migration's exact file
// that lists the findings of some of its statements. The record accepts each listed statement once,
// and prints it with its reason. A second CREATE SCHEMA, the same statement a second time, a statement
// that differs from the listed one in any byte, and a view in a schema whose CREATE SCHEMA the record
// accepts each keep their refusal. The control: a schema and a view in it that the record lists both
// pass.
func TestARecordAcceptsOnlyTheStatementsItLists(t *testing.T) {
	const view = "create view legion.claims as select token from public.claims where false;"
	for _, tc := range []struct {
		name, sql        string
		listed, refused  [][2]string
		acceptedByRecord bool
	}{
		{"the listed statement", "create schema legion;", [][2]string{{"CREATE SCHEMA", "create schema legion;"}}, nil, true},
		{"an extra CREATE SCHEMA of another name", "create schema legion;\ncreate schema probe;",
			[][2]string{{"CREATE SCHEMA", "create schema legion;"}}, [][2]string{{"CREATE SCHEMA", "create schema probe;"}}, true},
		{"the listed statement a second time", "create schema if not exists legion;\ncreate schema if not exists legion;",
			[][2]string{{"CREATE SCHEMA", "create schema if not exists legion;"}}, [][2]string{{"CREATE SCHEMA", "create schema if not exists legion;"}}, true},
		{"a changed CREATE SCHEMA", "create schema authorization legion;",
			[][2]string{{"CREATE SCHEMA", "create schema legion;"}}, [][2]string{{"CREATE SCHEMA", "create schema authorization legion;"}}, false},
		{"a view in a schema whose CREATE SCHEMA the record lists", "create schema legion;\n" + view,
			[][2]string{{"CREATE SCHEMA", "create schema legion;"}}, [][2]string{{"VIEW", view}}, true},
		{"control: a schema and a view in it that the record lists", "create schema legion;\n" + view,
			[][2]string{{"CREATE SCHEMA", "create schema legion;"}, {"VIEW", view}}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			var findings []string
			for _, listed := range tc.listed {
				findings = append(findings, listed[0]+" sha256:"+fileSum(listed[1]))
			}
			useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(tc.sql + "\n"), previous: []string{commitAt(t, "HEAD~1")},
				findings: findings, reason: "the probe's audit"})
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", false)
			if tc.acceptedByRecord {
				for _, listed := range tc.listed {
					if want := refusedAs(listed[0], listed[1]) + "\naccepted by record: the probe's audit\n"; !strings.Contains(out.String(), want) {
						t.Errorf("output = %q, want the record to accept %q", out.String(), want)
					}
				}
				if got := strings.Count(out.String(), "accepted by record"); got != len(tc.listed) {
					t.Errorf("output = %q, want the record to accept %d statements, not %d", out.String(), len(tc.listed), got)
				}
			}
			if len(tc.refused) == 0 {
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
				return
			}
			for _, refused := range tc.refused {
				if want := refusedAs(refused[0], refused[1]); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("check = %v with output %q, want a refusal of %q", err, out.String(), want)
				}
			}
			if !tc.acceptedByRecord && strings.Contains(out.String(), "accepted by record") {
				t.Errorf("output = %q, want the record to accept nothing", out.String())
			}
		})
	}
}
