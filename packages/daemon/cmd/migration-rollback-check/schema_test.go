//go:build cgo

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// refusedAs is the text that check prints for a statement it refuses with a finding that a record can
// accept: the statement's text, then its kind and the SHA-256 of that text.
func refusedAs(kind, statement string) string {
	return statement + "\nrecord finding: " + kind + " sha256:" + fileSum(statement)
}

// shadows is why check refuses a statement that creates object in a schema other than public.
func shadows(object string) string {
	return "creates " + object + " in a schema other than public, which can come before public on the search path \"$user\", public and take a name that the previous release writes without a schema"
}

// comesFirst is why no record can accept a statement that creates or renames a schema, or lets a role
// search or create in one.
func comesFirst(change string) string {
	return change + ", after which it can come before public on the search path \"$user\", public, where each later statement that names no schema, also in a later migration, creates its relation or type, which no audit of this migration can check"
}

// takesName is why check refuses a CREATE TABLE, VIEW or TYPE that names no schema and creates name,
// which the previous release has in public.
func takesName(name string) string {
	return "creates " + name + " with no schema, a name that the previous release has in public, where the statement fails or does nothing, so it takes effect only in a schema before public on the search path \"$user\", public, where it hides the previous release's " + name
}

func takesRunTimeName(name string) string {
	return "takes the name " + name + " in public, a name that the previous daemon gives at run time: on a database where that daemon has not run yet, such as a fresh one, the statement succeeds, and the previous daemon then runs without its own " + name
}

func createsRunTimeName(name string) string {
	return takesName(name) + "; " + takesRunTimeName(name)
}

// refusal is what check prints for one refused statement: its reason, then with a kind its text and
// the finding a record can list, and with no kind its text and no finding.
type refusal struct{ kind, statement, reason string }

func (r refusal) text() string {
	if r.kind == "" {
		return r.reason + ", so no record can accept it: " + r.statement
	}
	return r.reason + ": " + refusedAs(r.kind, r.statement)
}

// assertRefusals checks that err holds the text of each refusal, and that a refusal with no kind has
// no finding in err or in out.
func assertRefusals(t *testing.T, out string, err error, refused []refusal) {
	t.Helper()
	for _, r := range refused {
		if err == nil || !strings.Contains(err.Error(), r.text()) {
			t.Errorf("check = %v with output %q, want the refusal %q", err, out, r.text())
		}
		if sum := "sha256:" + fileSum(r.statement); r.kind == "" && (err != nil && strings.Contains(err.Error(), sum) || strings.Contains(out, sum)) {
			t.Errorf("check = %v with output %q, want no finding for %q", err, out, r.statement)
		}
	}
}

// TestAMigrationThatCreatesInASchemaOtherThanPublicRefusesWithNoRecord runs check with no record on
// a migration that creates a schema, or a relation or type in a schema other than public. The
// daemon's store code sets no search_path, so its sessions use PostgreSQL's default, "$user",
// public, and a deployment's connection string can put other schemas before public too. A schema
// named for the daemon's role comes before public, also when it already exists. A view, table or
// type in it then takes a name that the previous release's queries write without a schema, such as
// claims, from the one in public, and so does each relation or type that a later statement with no
// schema creates, also in a later migration. So a statement that creates or renames a schema, or
// gives a role a privilege on one or makes a role its owner, refuses with no finding: no audit of
// one migration can check the later ones. Each CREATE TABLE, VIEW or TYPE that names another schema
// than public or pg_temp refuses with the finding of its kind and the SHA-256 of its text, which a
// record can list after an audit, and keeps its other refusals. pg_catalog comes first on every
// search path. An enum in a temporary schema named pg_temp_N refuses too: PostgreSQL lets a role
// that may create in another session's temporary schema put a type there, and that session finds it
// first for a type named with no schema. A table or view in public, with or without the schema's
// name, cannot take a name from one there, and a temporary one is in the migration's own temporary
// schema, which no session of the previous release searches: PostgreSQL creates a relation in a
// pg_temp_N only for the session whose schema it is. Each passes with no refusal.
func TestAMigrationThatCreatesInASchemaOtherThanPublicRefusesWithNoRecord(t *testing.T) {
	const view = "create view legion.claims as select token from public.claims where false;"
	schema := comesFirst("creates a schema")
	for _, tc := range []struct {
		name, sql string
		refused   []refusal
	}{
		{"a schema named for the daemon's role", "create schema legion;", []refusal{{"", "create schema legion;", schema}}},
		{"a schema named for a role by AUTHORIZATION", "create schema authorization legion;", []refusal{{"", "create schema authorization legion;", schema}}},
		{"a schema named for the current role", "create schema authorization current_user;", []refusal{{"", "create schema authorization current_user;", schema}}},
		{"a schema created only if it does not exist", "create schema if not exists legion;", []refusal{{"", "create schema if not exists legion;", schema}}},
		{"a schema with a view in it", "create schema legion create view claims as select token from public.claims where false;",
			[]refusal{{"", "create schema legion create view claims as select token from public.claims where false;", schema}}},
		{"a view in the new schema that takes the name claims", "create schema legion;\n" + view,
			[]refusal{{"", "create schema legion;", schema}, {"VIEW", view, shadows("legion.claims")}}},
		{"a schema renamed for the daemon's role", "alter schema probe rename to legion;", []refusal{{"", "alter schema probe rename to legion;", comesFirst("renames schema probe")}}},
		{"a schema whose owner becomes the daemon's role", "alter schema legion owner to legion;", []refusal{{"", "alter schema legion owner to legion;", comesFirst("changes the owner of schema legion")}}},
		{"USAGE on a schema", "grant usage on schema legion to legion;", []refusal{{"", "grant usage on schema legion to legion;", comesFirst("grants a privilege on schema legion")}}},
		{"CREATE on a schema", "grant create on schema legion to public;", []refusal{{"", "grant create on schema legion to public;", comesFirst("grants a privilege on schema legion")}}},
		{"every privilege on public and another schema", "grant all on schema public, legion to legion;",
			[]refusal{{"", "grant all on schema public, legion to legion;", comesFirst("grants a privilege on schema legion")}}},
		{"a view in a role schema that already exists", view, []refusal{{"VIEW", view, shadows("legion.claims")}}},
		{"a table in a role schema that already exists", "create table legion.claims (token text);",
			[]refusal{{"CREATE", "create table legion.claims (token text);", shadows("legion.claims")}}},
		{"a table created only if it does not exist in a role schema", "create table if not exists legion.claims (token text);",
			[]refusal{{"CREATE", "create table if not exists legion.claims (token text);", shadows("legion.claims")}}},
		{"an enum in a role schema", "create type legion.probe_state as enum ('ok');",
			[]refusal{{"CREATE ENUM", "create type legion.probe_state as enum ('ok');", shadows("legion.probe_state")}}},
		{"a composite type in a role schema", "create type legion.probe_row as (token text);",
			[]refusal{{"COMPOSITE TYPE", "create type legion.probe_row as (token text);", shadows("legion.probe_row")}}},
		{"a view in pg_catalog", "create view pg_catalog.claims as select token from public.claims where false;",
			[]refusal{{"VIEW", "create view pg_catalog.claims as select token from public.claims where false;", shadows("pg_catalog.claims")}}},
		{"a view in a quoted schema whose name differs from public only in case", `create view "Public".claims as select token from public.claims where false;`,
			[]refusal{{"VIEW", `create view "Public".claims as select token from public.claims where false;`, shadows("Public.claims")}}},
		{"a view that replaces one in a role schema keeps its own refusal", "create or replace view legion.claims as select token from public.claims where false;",
			[]refusal{{"VIEW", "create or replace view legion.claims as select token from public.claims where false;", shadows("legion.claims") + "; cannot classify migration statement"}}},
		{"an enum in a temporary schema named by its own name, which can be another session's", "create type pg_temp_3.probe_state as enum ('ok');",
			[]refusal{{"CREATE ENUM", "create type pg_temp_3.probe_state as enum ('ok');",
				"creates pg_temp_3.probe_state in pg_temp_3, a temporary schema that can be another session's, which that session searches first for a type named with no schema"}}},
		{"control: a table in public", "create table probe_new (id integer);", nil},
		{"control: a view in public", "create view probe_view as select 1 as id;", nil},
		{"control: a table that names public", "create table public.probe_new (id integer);", nil},
		{"control: a view that names public", "create view public.probe_view as select 1 as id;", nil},
		{"control: an enum and a composite type that name public", "create type public.probe_state as enum ('ok');\ncreate type public.probe_row as (token text);", nil},
		{"control: a temporary table that names pg_temp", "create temporary table pg_temp.probe_rows (id integer);", nil},
		{"control: a temporary view", "create temp view probe_view as select 1 as id;", nil},
		{"control: an enum that names pg_temp", "create type pg_temp.probe_state as enum ('ok');", nil},
		{"control: a table, a view and a composite type in a temporary schema named by its own name",
			"create table pg_temp_3.probe_rows (id integer);\ncreate view pg_temp_3.probe_view as select 1 as id;\ncreate type pg_temp_3.probe_row as (id integer);", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if len(tc.refused) == 0 {
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
				return
			}
			assertRefusals(t, out.String(), err, tc.refused)
		})
	}
}

// TestARecordAcceptsOnlyTheStatementsItLists runs check under a record of the migration's exact file
// that lists the findings of some of its statements. The record accepts each listed statement once,
// and prints it with its reason. A second view, the same statement a second time, and a statement
// that differs from the listed one in any byte each keep their refusal. The record accepts no
// statement that creates or renames a schema or grants a privilege on one, though it lists the
// statement's finding: after CREATE SCHEMA AUTHORIZATION CURRENT_USER, the store's CREATE TABLE IF
// NOT EXISTS claims, which names no schema, would create an empty table claims in that schema with no
// refusal. The controls: a GRANT and a REVOKE on public, a REVOKE on another schema, which lets no
// role search a schema it did not search before, an owner change of public, and a view and a table in
// a role schema, that the record lists each pass.
func TestARecordAcceptsOnlyTheStatementsItLists(t *testing.T) {
	const view = "create view legion.claims as select token from public.claims where false;"
	const table = "create table if not exists legion.claims (token text);"
	const other = "create view legion.probe_view as select 1 as id;"
	const current = "create schema authorization current_user;"
	const grantPublic = "grant usage on schema public to legion;"
	const revokePublic = "revoke create on schema public from public;"
	const revokeOther = "revoke usage on schema legion from legion;"
	const ownerPublic = "alter schema public owner to legion;"
	for _, tc := range []struct {
		name, sql string
		// listed holds the kind and the text of each statement whose finding the record lists, and
		// accepted those the record accepts, each once.
		listed, accepted [][2]string
		refused          []refusal
	}{
		{"the listed statement", view, [][2]string{{"VIEW", view}}, [][2]string{{"VIEW", view}}, nil},
		{"a second view of another name", view + "\n" + other,
			[][2]string{{"VIEW", view}}, [][2]string{{"VIEW", view}}, []refusal{{"VIEW", other, shadows("legion.probe_view")}}},
		{"the listed statement a second time", table + "\n" + table,
			[][2]string{{"CREATE", table}}, [][2]string{{"CREATE", table}}, []refusal{{"CREATE", table, shadows("legion.claims")}}},
		{"a changed statement", "create table legion.claims (token text, note text);",
			[][2]string{{"CREATE", "create table legion.claims (token text);"}}, nil,
			[]refusal{{"CREATE", "create table legion.claims (token text, note text);", shadows("legion.claims")}}},
		{"a schema for the current role before the store's CREATE TABLE IF NOT EXISTS with no schema", current + "\ncreate table if not exists claims (token text);",
			[][2]string{{"CREATE SCHEMA", current}}, nil, []refusal{{"", current, comesFirst("creates a schema")}}},
		{"a schema and a view in it", "create schema legion;\n" + view,
			[][2]string{{"CREATE SCHEMA", "create schema legion;"}, {"VIEW", view}}, [][2]string{{"VIEW", view}},
			[]refusal{{"", "create schema legion;", comesFirst("creates a schema")}}},
		{"a schema renamed for the daemon's role", "alter schema probe rename to legion;",
			[][2]string{{"RENAME", "alter schema probe rename to legion;"}}, nil,
			[]refusal{{"", "alter schema probe rename to legion;", comesFirst("renames schema probe")}}},
		{"USAGE and CREATE on a schema", "grant usage, create on schema legion to legion;",
			[][2]string{{"GRANT", "grant usage, create on schema legion to legion;"}}, nil,
			[]refusal{{"", "grant usage, create on schema legion to legion;", comesFirst("grants a privilege on schema legion")}}},
		{"control: a GRANT and a REVOKE on public", grantPublic + "\n" + revokePublic,
			[][2]string{{"GRANT", grantPublic}, {"GRANT", revokePublic}}, [][2]string{{"GRANT", grantPublic}, {"GRANT", revokePublic}}, nil},
		{"control: a REVOKE on a schema other than public", revokeOther,
			[][2]string{{"GRANT", revokeOther}}, [][2]string{{"GRANT", revokeOther}}, nil},
		{"control: an owner change of public", ownerPublic,
			[][2]string{{"ALTER OWNER", ownerPublic}}, [][2]string{{"ALTER OWNER", ownerPublic}}, nil},
		{"control: a view and a table in a role schema", view + "\n" + table,
			[][2]string{{"VIEW", view}, {"CREATE", table}}, [][2]string{{"VIEW", view}, {"CREATE", table}}, nil},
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
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			for _, accepted := range tc.accepted {
				if want := refusedAs(accepted[0], accepted[1]) + "\naccepted by record: the probe's audit\n"; !strings.Contains(out.String(), want) {
					t.Errorf("output = %q, want the record to accept %q", out.String(), want)
				}
			}
			if got := strings.Count(out.String(), "accepted by record"); got != len(tc.accepted) {
				t.Errorf("output = %q, want the record to accept %d statements, not %d", out.String(), len(tc.accepted), got)
			}
			if len(tc.refused) == 0 {
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
				return
			}
			assertRefusals(t, out.String(), err, tc.refused)
		})
	}
}

// TestAnIndexOrASequenceInASchemaOtherThanPublicRefuses runs check with no record on a migration that
// creates an index, or adds a column that has a sequence, on a table in a schema other than public.
// PostgreSQL puts an index, and the sequence of a serial or identity column, in its table's schema,
// where it takes a name from a table of public as a table there does: an index claims in a schema
// before public makes each query of claims with no schema fail. So each such statement refuses with
// its finding, which a record can accept after an audit, and keeps its other refusals. So does an
// ALTER TABLE of a table there that adds a PRIMARY KEY or UNIQUE constraint, whose index PostgreSQL
// puts there too, and a table of public whose identity column names its sequence in another schema.
// The same statements on a table of public, on a table named with no schema, or on a temporary table
// pass, as do a column that has no sequence and a sequence that SEQUENCE NAME puts in public; an added
// PRIMARY KEY or UNIQUE constraint there refuses only as a constraint that can reject an earlier write,
// with no finding, and not for its schema.
func TestAnIndexOrASequenceInASchemaOtherThanPublicRefuses(t *testing.T) {
	const hash = "create index claims on legion.probe using hash (token);"
	const unnamed = "create index on legion.probe using hash (token);"
	const btree = "create index claims on legion.probe (token);"
	const unique = "create unique index claims on legion.probe (token);"
	const partial = "create index claims on legion.probe using hash (token) where token <> '';"
	const serial = "alter table legion.probe add column id serial;"
	const bigserial = "alter table legion.probe add column note text, add column id bigserial;"
	const identity = "alter table legion.probe add column id bigint generated always as identity;"
	const addIdentity = "alter table legion.probe alter column id add generated always as identity;"
	const namedSequence = "create table public.probe (id bigint generated always as identity (sequence name legion.probe_ids));"
	const addUnique = "alter table legion.probe add constraint probe_token unique (token);"
	const primary = "alter table legion.probe add primary key (token);"
	for _, tc := range []struct {
		name, sql string
		refused   []refusal
		// also is another refusal of the statement that stays.
		also string
	}{
		{"a hash index named claims", hash, []refusal{{"INDEX", hash, shadows("index claims on legion.probe")}}, ""},
		{"a hash index with no name", unnamed, []refusal{{"INDEX", unnamed, shadows("an index on legion.probe")}}, ""},
		{"a B-tree index, which keeps the refusal that asks for the replay", btree, []refusal{{"INDEX", btree, shadows("index claims on legion.probe")}},
			"B-tree index claims on legion.probe requires PostgreSQL replay to prove column bounds in the previous release: " + btree},
		{"a unique index, which keeps its refusal of the UNIQUE index", unique, []refusal{{"INDEX", unique, shadows("index claims on legion.probe")}},
			"adds a UNIQUE index to legion.probe"},
		{"an index with a WHERE predicate keeps that reason", partial,
			[]refusal{{"INDEX", partial, shadows("index claims on legion.probe") + "; index claims on legion.probe has a WHERE predicate"}}, ""},
		{"a serial column", serial, []refusal{{"ALTER TABLE", serial, shadows("the sequence of legion.probe.id")}}, ""},
		{"a bigserial column after a text column", bigserial, []refusal{{"ALTER TABLE", bigserial, shadows("the sequence of legion.probe.id")}}, ""},
		{"an identity column keeps its own reason", identity,
			[]refusal{{"ALTER TABLE", identity, shadows("the sequence of legion.probe.id") + "; cannot classify migration statement"}}, ""},
		{"identity added to a column keeps its own reason", addIdentity,
			[]refusal{{"ALTER TABLE", addIdentity, shadows("the sequence of legion.probe.id") + "; cannot classify migration statement"}}, ""},
		{"an identity column of a table of public whose sequence is in a role schema", namedSequence,
			[]refusal{{"CREATE", namedSequence, shadows("sequence legion.probe_ids")}}, ""},
		{"a UNIQUE constraint added to a table of a role schema", addUnique, []refusal{{"ALTER TABLE", addUnique, shadows("index probe_token on legion.probe")}}, ""},
		{"a PRIMARY KEY with no name added to a table of a role schema", primary, []refusal{{"ALTER TABLE", primary, shadows("an index on legion.probe")}}, ""},
		{"control: a hash index on a table that names public", "create index claims_hash on public.probe using hash (token);", nil, ""},
		{"control: a hash index on a table named with no schema", "create index probe_hash on probe using hash (token);", nil, ""},
		{"control: a hash index on a temporary table", "create temp table probe_rows (token text);\ncreate index probe_rows_hash on pg_temp.probe_rows using hash (token);", nil, ""},
		{"control: a hash index on a table of a temporary schema named by its own name", "create index probe_hash on pg_temp_3.probe using hash (token);", nil, ""},
		{"control: serial columns on tables of public, with no schema and of pg_temp_3",
			"alter table public.probe add column id serial;\nalter table probe add column id serial;\nalter table pg_temp_3.probe add column id serial;", nil, ""},
		{"control: a column with no sequence on a table of a role schema", "alter table legion.probe add column note text;", nil, ""},
		{"control: a sequence that SEQUENCE NAME puts in public", "create table public.probe (id bigint generated always as identity (sequence name probe_ids));", nil, ""},
		{"control: a UNIQUE constraint added to a table of public refuses only as a constraint",
			"alter table public.probe add constraint probe_token unique (token);", nil, "adds a UNIQUE constraint to public.probe"},
		{"control: a UNIQUE constraint added to a table named with no schema refuses only as a constraint",
			"alter table probe add constraint probe_token unique (token);", nil, "adds a UNIQUE constraint to public.probe"},
		{"control: a PRIMARY KEY added to a table of pg_temp_3 refuses only as a constraint",
			"alter table pg_temp_3.probe add primary key (token);", nil, "adds a PRIMARY KEY constraint to pg_temp_3.probe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if len(tc.refused) == 0 {
				// A control refuses for no schema: with also, only for that other reason.
				if err != nil && (tc.also == "" || !strings.Contains(err.Error(), tc.also) ||
					strings.Contains(err.Error(), "in a schema other than public") || strings.Contains(err.Error(), "a temporary schema")) {
					t.Errorf("check = %v with output %q, want no refusal but %q", err, out.String(), tc.also)
				}
				if tc.also != "" && err == nil {
					t.Errorf("check passed, want the statement's own refusal %q", tc.also)
				}
				return
			}
			assertRefusals(t, out.String(), err, tc.refused)
			if tc.also != "" && (err == nil || !strings.Contains(err.Error(), tc.also)) {
				t.Errorf("check = %v, want the statement's other refusal %q too", err, tc.also)
			}
		})
	}
}

// TestAnIndexInASchemaOtherThanPublicRefusesBeforeTheReplay runs check with -replay. A B-tree or hash
// index on a table in a schema other than public refuses with its finding before the replay starts.
// Under a record that lists the finding, the check goes on to the replay, which still checks the
// B-tree index, and stops here for want of a PostgreSQL server. The control: a B-tree index on a
// table of public goes on to the replay.
func TestAnIndexInASchemaOtherThanPublicRefusesBeforeTheReplay(t *testing.T) {
	const replay = "rollback replay requires an isolated PostgreSQL server in LEGION_TEST_PG_DSN"
	const btree = "create index claims on legion.probe (token);"
	const hash = "create index claims on legion.probe using hash (token);"
	for _, tc := range []struct {
		name, sql string
		listed    bool
		refused   []refusal
	}{
		{"a B-tree index", btree, false, []refusal{{"INDEX", btree, shadows("index claims on legion.probe")}}},
		{"a hash index", hash, false, []refusal{{"INDEX", hash, shadows("index claims on legion.probe")}}},
		{"a B-tree index whose finding a record lists", btree, true, nil},
		{"control: a B-tree index on a table of public", "create index claims_token on public.probe (token);", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			var records []acceptedMigration
			if tc.listed {
				records = append(records, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(tc.sql + "\n"), previous: []string{commitAt(t, "HEAD~1")},
					findings: []string{"INDEX sha256:" + fileSum(tc.sql)}, reason: "the probe's audit"})
			}
			useRecords(t, records...)
			t.Setenv("LEGION_TEST_PG_DSN", "")
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runWithReplay)
			if len(tc.refused) == 0 {
				if err == nil || err.Error() != replay {
					t.Errorf("check -replay = %v with output %q, want only the replay's own refusal %q", err, out.String(), replay)
				}
				if want := refusedAs("INDEX", tc.sql) + "\naccepted by record: the probe's audit\n"; tc.listed && !strings.Contains(out.String(), want) {
					t.Errorf("output = %q, want the record to accept %q", out.String(), want)
				}
				return
			}
			assertRefusals(t, out.String(), err, tc.refused)
			if err != nil && strings.Contains(err.Error(), replay) {
				t.Errorf("check -replay = %v, want the refusal before the replay", err)
			}
		})
	}
}

// TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses runs check on a migration that creates,
// with no schema, a table, view or type whose name the previous release's migrations leave in public.
// PostgreSQL creates a relation or type whose statement names no schema in the first schema of the
// search path that exists and that the role may use. In public such a statement fails, or with IF NOT
// EXISTS does nothing, so it takes effect only where a schema comes before public, such as a schema
// named for the daemon's role that someone made outside the migrations, and there it hides the
// previous release's. So it refuses with its finding, which a record can accept after an audit. The
// controls pass: a table and a view of a new name, a table that names public, a temporary table, a
// table of a name that the previous release dropped, one of a name it renamed a table from, and one of
// the name of an index that it created on a temporary table, which PostgreSQL finds first for a table
// named with no schema.
// For each other statement kind that previousNames reads, a name that it leaves in public refuses, and
// the control passes: the same kind in another schema, the old name of a rename, a name moved out of
// public, and a dropped type or domain. A DROP of a type or domain in another schema keeps the one in
// public. An index goes with its table, as in PostgreSQL: its name refuses after a rename of the table
// or a move of the table into public, and passes after a DROP of the table, a rename and a DROP, a move
// out of public, or a DROP of the index. A name that a statement gives as public.name counts as one with
// no schema, in a create and in a DROP. PostgreSQL puts an index in its table's schema, so a CREATE
// INDEX on a table named with no schema refuses for the name of the index, also with IF NOT EXISTS,
// and so do the index of a named PRIMARY KEY, UNIQUE or EXCLUDE constraint and the sequence that an
// identity column names with SEQUENCE NAME, in a CREATE TABLE and in an ALTER TABLE. An index that
// takes the name of an index refuses too. Their controls pass: a table, an index, constraints and a
// sequence of new names, an index claims on a table that names public, and a temporary table with a
// constraint or an index named claims. A temporary table of the previous release is in pg_temp, which
// a name with no schema finds first: a DROP or a rename of that name keeps the table of the name in
// public, and neither the temporary table nor its index adds a name. An index created only if it did
// not exist, whose name a table had, leaves that table in place when its own table is dropped. The
// index of a named constraint and the sequence that SEQUENCE NAME names in a previous migration count
// too, also where ALTER TABLE adds the constraint, after a RENAME CONSTRAINT, whose new name PostgreSQL
// gives the index, and after a move of the table to public, and so does the new name of a RENAME
// CONSTRAINT of a constraint with no index, which the check does not tell apart; their controls pass:
// the index of a constraint that ALTER TABLE drops, of one whose table a DROP removes and of one of a
// temporary table, and the old name of a RENAME CONSTRAINT. A DROP CONSTRAINT or a RENAME CONSTRAINT of
// a foreign key keeps an index of the same name on its table, as in PostgreSQL, which lets an index and
// a constraint with no index share a name; the control is the index of a UNIQUE constraint that ALTER
// TABLE adds and drops on that table. A RENAME CONSTRAINT on a temporary table of a constraint with no
// index gives no relation its new name, so an index on the table of that name in public refuses; the
// control is an index on the temporary table. PostgreSQL links a sequence that SEQUENCE NAME puts in
// public for a table in another schema to the table of the same name in public, which must exist, and
// drops it with that table: it refuses after a DROP, a move to a third schema or a rename of the table
// whose column names it, and passes after a DROP of the table in public; the other control is a
// sequence in its table's schema that a DROP of the table removes. A DROP of a temporary index, also
// after a rename of its table, keeps the index of its name in public, and so does a DROP of a temporary
// table renamed to a name in public; the control is a name in public that a second DROP removes.
func TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses(t *testing.T) {
	const previous = "create table claims (token text primary key);\n" +
		"create type claim_state as enum ('open');\n" +
		"create table retired (id integer);\n" +
		"drop table retired;\n" +
		"create table first_name (id integer);\n" +
		"alter table first_name rename to second_name;\n" +
		"create schema side;\n" +
		"create view claim_view as select token from claims;\n" +
		"create view side.side_view as select 1 as id;\n" +
		"create materialized view claim_totals as select count(*) as n from claims;\n" +
		"create materialized view side.side_totals as select 1 as n;\n" +
		"create table claim_copy as select token from claims;\n" +
		"create table side.side_copy as select 1 as id;\n" +
		"create sequence claim_numbers;\n" +
		"create sequence side.side_numbers;\n" +
		"create index claims_by_token on claims (token);\n" +
		"create table side.side_host (id integer);\n" +
		"create index side_by_id on side.side_host (id);\n" +
		"create domain token_text as text;\n" +
		"create domain side.side_text as text;\n" +
		"create type claim_span as range (subtype = int4);\n" +
		"create type side.side_span as range (subtype = int4);\n" +
		"create foreign table claim_remote (token text) server probe_server;\n" +
		"create foreign table side.side_remote (token text) server probe_server;\n" +
		"create table side.arrival (id integer);\n" +
		"alter table side.arrival set schema public;\n" +
		"create table departure (id integer);\n" +
		"alter table departure set schema side;\n" +
		"create type side.arrival_state as enum ('a');\n" +
		"alter type side.arrival_state set schema public;\n" +
		"create type departure_state as enum ('a');\n" +
		"alter type departure_state set schema side;\n" +
		"create table shed (id integer constraint shed_key unique);\n" +
		"create table pen (id integer);\n" +
		"alter table pen add constraint pen_key unique (id);\n" +
		"create table silo (id bigint generated always as identity (sequence name silo_ids));\n" +
		"create table coop (id integer constraint coop_key unique);\n" +
		"drop table coop;\n" +
		"create table awning (id integer, constraint awning_key unique (id));\n" +
		"alter table awning drop constraint awning_key;\n" +
		"create table barn (id integer constraint barn_old unique);\n" +
		"alter table barn rename constraint barn_old to barn_new;\n" +
		"create table stable (id integer constraint stable_check check (id > 0));\n" +
		"alter table stable rename constraint stable_check to stable_rule;\n" +
		"create temp table hutch (id integer constraint hutch_key unique);\n" +
		"create table side.loft (id integer constraint loft_key unique);\n" +
		"alter table side.loft set schema public;\n" +
		"create table orders (id integer primary key, customer_id integer);\n" +
		"create index orders_customer_fk on orders (customer_id);\n" +
		"alter table orders add constraint orders_customer_fk foreign key (customer_id) references orders (id);\n" +
		"alter table orders drop constraint orders_customer_fk;\n" +
		"create index orders_rep_fk on orders (customer_id);\n" +
		"alter table orders add constraint orders_rep_fk foreign key (customer_id) references orders (id);\n" +
		"alter table orders rename constraint orders_rep_fk to orders_rep_ref;\n" +
		"alter table orders add constraint orders_customer_key unique (customer_id);\n" +
		"alter table orders drop constraint orders_customer_key;\n" +
		"create table marker (id integer);\n" +
		"create temp table tent (id integer constraint tent_check check (id > 0));\n" +
		"alter table tent rename constraint tent_check to marker;\n" +
		"create index marker_by_id on marker (id);\n" +
		"create index tent_by_id on tent (id);\n" +
		"create table kiosk (id integer);\n" +
		"create table booth (id integer);\n" +
		"create table forge (id integer);\n" +
		"create table anvil (id integer);\n" +
		"create table side.kiosk (id bigint generated always as identity (sequence name public.kiosk_ids));\n" +
		"create table side.booth (id bigint generated always as identity (sequence name public.booth_ids));\n" +
		"create table side.forge (id bigint generated always as identity (sequence name public.forge_ids));\n" +
		"create table side.anvil (id bigint generated always as identity (sequence name public.anvil_ids));\n" +
		"drop table kiosk;\n" +
		"drop table side.booth;\n" +
		"create schema archive;\n" +
		"alter table side.forge set schema archive;\n" +
		"alter table side.anvil rename to anvil_new;\n" +
		"create table lathe (id bigint generated always as identity (sequence name lathe_ids));\n" +
		"drop table lathe;\n" +
		"create index old_by_token on claims (token);\n" +
		"alter index old_by_token rename to new_by_token;\n" +
		"create view old_view as select 1 as id;\n" +
		"alter view old_view rename to new_view;\n" +
		"create type old_state as enum ('a');\n" +
		"alter type old_state rename to new_state;\n" +
		"create domain old_text as text;\n" +
		"alter domain old_text rename to new_text;\n" +
		"create type dropped_state as enum ('a');\n" +
		"drop type dropped_state;\n" +
		"create type kept_state as enum ('a');\n" +
		"create type side.kept_state as enum ('a');\n" +
		"drop type side.kept_state;\n" +
		"create domain dropped_text as text;\n" +
		"drop domain dropped_text;\n" +
		"create domain kept_text as text;\n" +
		"create domain side.kept_text as text;\n" +
		"drop domain side.kept_text;\n" +
		"create table parked (id integer);\n" +
		"create index parked_by_id on parked (id);\n" +
		"drop table parked;\n" +
		"create table lodge_old (id integer);\n" +
		"create index lodge_by_id on lodge_old (id);\n" +
		"alter table lodge_old rename to lodge_new;\n" +
		"create table host_old (id integer);\n" +
		"create index host_by_id on host_old (id);\n" +
		"alter table host_old rename to host_new;\n" +
		"drop table host_new;\n" +
		"create table roamer (id integer);\n" +
		"create index roamer_by_id on roamer (id);\n" +
		"alter table roamer set schema side;\n" +
		"create table side.visitor (id integer);\n" +
		"create index visitor_by_id on side.visitor (id);\n" +
		"alter table side.visitor set schema public;\n" +
		"create index gone_by_token on claims (token);\n" +
		"drop index gone_by_token;\n" +
		"create table shelf (id integer);\n" +
		"create index shelf_by_id_old on shelf (id);\n" +
		"alter index shelf_by_id_old rename to shelf_by_id;\n" +
		"drop table shelf;\n" +
		"create table public.named_public (id integer);\n" +
		"create table dropped_by_name (id integer);\n" +
		"drop table public.dropped_by_name;\n" +
		"create table kept_rows (id integer);\n" +
		"create temp table kept_rows (id integer);\n" +
		"drop table kept_rows;\n" +
		"create table roster (id integer);\n" +
		"create temp table roster (id integer);\n" +
		"alter table roster rename to roster_old;\n" +
		"create temp table scratch_host (id integer);\n" +
		"create index scratch_by_id on scratch_host (id);\n" +
		"create table held (id integer);\n" +
		"create table holder (token text);\n" +
		"create index if not exists held on holder (token);\n" +
		"drop table holder;\n" +
		"create index stall_by_id on claims (token);\n" +
		"create temp table stall (id integer);\n" +
		"create index stall_by_id on stall (id);\n" +
		"drop index stall_by_id;\n" +
		"create table yard (id integer);\n" +
		"create temp table yard (id integer);\n" +
		"drop table yard;\n" +
		"drop table yard;\n" +
		"create table veranda_new (id integer);\n" +
		"create temp table veranda (id integer);\n" +
		"alter table veranda rename to veranda_new;\n" +
		"drop table veranda_new;\n" +
		"create index lamp_by_id on claims (token);\n" +
		"create temp table lamp (id integer);\n" +
		"create index lamp_by_id on lamp (id);\n" +
		"alter table lamp rename to lamp_renamed;\n" +
		"drop index lamp_by_id;\n"
	const view = "create view claims as select token from public.claims where false;"
	const table = "create table if not exists claims (token text);"
	const plain = "create table claims (token text);"
	const enum = "create type claim_state as enum ('open');"
	const composite = "create type claims as (token text);"
	const renamed = "create table if not exists second_name (id integer);"
	const probe = "create table probe (token text);"
	const hashIndex = "create index claims on probe using hash (token);"
	const hashIndexIfNotExists = "create index if not exists claims on probe using hash (token);"
	const addUnique = "alter table probe add constraint claims unique (token);"
	const addIdentity = "alter table probe add column id bigint generated always as identity (sequence name claims);"
	const indexOfIndex = "create index claims_by_token on probe using hash (token);"
	type unqualified struct {
		name, sql string
		// listed holds the kind and the text of the statement whose finding a record lists.
		listed  [][2]string
		refused []refusal
	}
	// refuses gives the case of a statement that refuses with its finding of the kind kind, since it
	// creates name.
	refuses := func(title, kind, name, sql string) unqualified {
		return unqualified{title, sql, nil, []refusal{{kind, sql, takesName(name)}}}
	}
	for _, tc := range []unqualified{
		{"a view that takes the name claims", view, nil, []refusal{{"VIEW", view, takesName("claims")}}},
		{"a table created only if it does not exist that takes the name claims", table, nil, []refusal{{"CREATE", table, takesName("claims")}}},
		{"a table that takes the name claims", plain, nil, []refusal{{"CREATE", plain, takesName("claims")}}},
		{"an enum that takes the name of an enum", enum, nil, []refusal{{"CREATE ENUM", enum, takesName("claim_state")}}},
		{"a composite type that takes the name of a table", composite, nil, []refusal{{"COMPOSITE TYPE", composite, takesName("claims")}}},
		{"a table that takes the name a table was renamed to", renamed, nil, []refusal{{"CREATE", renamed, takesName("second_name")}}},
		{"a record that lists the finding accepts the table", table, [][2]string{{"CREATE", table}}, nil},
		{"control: a table of a new name", "create table if not exists probe_rows (token text);", nil, nil},
		{"control: a view of a new name", "create view probe_view as select 1 as id;", nil, nil},
		{"control: a table that names public", "create table if not exists public.claims (token text);", nil, nil},
		{"control: a temporary table", "create temp table claims (token text);", nil, nil},
		{"control: a table of a name the previous release dropped", "create table retired (id integer);", nil, nil},
		{"control: a table of the name a table was renamed from", "create table first_name (id integer);", nil, nil},
		refuses("a table that takes the name of a view", "CREATE", "claim_view", "create table if not exists claim_view (id integer);"),
		{"control: a table of the name of a view in another schema", "create table side_view (id integer);", nil, nil},
		refuses("a table that takes the name of a materialized view", "CREATE", "claim_totals", "create table claim_totals (id integer);"),
		{"control: a table of the name of a materialized view in another schema", "create table side_totals (id integer);", nil, nil},
		refuses("a table that takes the name of a table created as a query", "CREATE", "claim_copy", "create table claim_copy (id integer);"),
		{"control: a table of the name of a table created as a query in another schema", "create table side_copy (id integer);", nil, nil},
		refuses("a table that takes the name of a sequence", "CREATE", "claim_numbers", "create table claim_numbers (id integer);"),
		{"control: a table of the name of a sequence in another schema", "create table side_numbers (id integer);", nil, nil},
		refuses("a table that takes the name of an index", "CREATE", "claims_by_token", "create table claims_by_token (id integer);"),
		{"control: a table of the name of an index in another schema", "create table side_by_id (id integer);", nil, nil},
		refuses("an enum that takes the name of a domain", "CREATE ENUM", "token_text", "create type token_text as enum ('x');"),
		{"control: an enum of the name of a domain in another schema", "create type side_text as enum ('x');", nil, nil},
		refuses("a table that takes the name of a range type", "CREATE", "claim_span", "create table claim_span (id integer);"),
		{"control: a table of the name of a range type in another schema", "create table side_span (id integer);", nil, nil},
		refuses("a table that takes the name of a foreign table", "CREATE", "claim_remote", "create table claim_remote (id integer);"),
		{"control: a table of the name of a foreign table in another schema", "create table side_remote (id integer);", nil, nil},
		refuses("a table that takes the name of a table moved into public", "CREATE", "arrival", "create table arrival (id integer);"),
		{"control: a table of the name of a table moved out of public", "create table departure (id integer);", nil, nil},
		refuses("an enum that takes the name of a type moved into public", "CREATE ENUM", "arrival_state", "create type arrival_state as enum ('a');"),
		{"control: an enum of the name of a type moved out of public", "create type departure_state as enum ('a');", nil, nil},
		refuses("a table that takes the name an index was renamed to", "CREATE", "new_by_token", "create table new_by_token (id integer);"),
		{"control: a table of the name an index was renamed from", "create table old_by_token (id integer);", nil, nil},
		refuses("a view that takes the name a view was renamed to", "VIEW", "new_view", "create view new_view as select 1 as id;"),
		{"control: a view of the name a view was renamed from", "create view old_view as select 1 as id;", nil, nil},
		refuses("an enum that takes the name a type was renamed to", "CREATE ENUM", "new_state", "create type new_state as enum ('a');"),
		{"control: an enum of the name a type was renamed from", "create type old_state as enum ('a');", nil, nil},
		refuses("an enum that takes the name a domain was renamed to", "CREATE ENUM", "new_text", "create type new_text as enum ('a');"),
		{"control: an enum of the name a domain was renamed from", "create type old_text as enum ('a');", nil, nil},
		refuses("an enum that takes the name of a type dropped only in another schema", "CREATE ENUM", "kept_state", "create type kept_state as enum ('a');"),
		{"control: an enum of the name of a dropped type", "create type dropped_state as enum ('a');", nil, nil},
		refuses("an enum that takes the name of a domain dropped only in another schema", "CREATE ENUM", "kept_text", "create type kept_text as enum ('a');"),
		{"control: an enum of the name of a dropped domain", "create type dropped_text as enum ('a');", nil, nil},
		{"control: a table of the name of an index whose table the previous release dropped", "create table parked_by_id (id integer);", nil, nil},
		refuses("a table that takes the name of an index whose table was renamed", "CREATE", "lodge_by_id", "create table lodge_by_id (id integer);"),
		{"control: a table of the name of an index whose table was renamed and then dropped", "create table host_by_id (id integer);", nil, nil},
		{"control: a table of the name of an index whose table was moved out of public", "create table roamer_by_id (id integer);", nil, nil},
		refuses("a table that takes the name of an index whose table was moved into public", "CREATE", "visitor_by_id", "create table visitor_by_id (id integer);"),
		{"control: a table of the name of a dropped index", "create table gone_by_token (id integer);", nil, nil},
		{"control: a table of the name of a renamed index whose table was dropped", "create table shelf_by_id (id integer);", nil, nil},
		refuses("a table that takes the name of a table created as public.name", "CREATE", "named_public", "create table named_public (id integer);"),
		{"control: a table of the name of a table dropped as public.name", "create table dropped_by_name (id integer);", nil, nil},
		refuses("a table that takes the name of a table whose temporary namesake was dropped", "CREATE", "kept_rows", "create table kept_rows (id integer);"),
		refuses("a table that takes the name of a table whose temporary namesake was renamed", "CREATE", "roster", "create table roster (id integer);"),
		{"control: a table of the name a temporary table was renamed to", "create table roster_old (id integer);", nil, nil},
		{"control: a table of the name of a temporary table", "create table scratch_host (id integer);", nil, nil},
		{"control: a table of the name of an index of a temporary table", "create table scratch_by_id (id integer);", nil, nil},
		refuses("a table that takes the name of a table that an index created only if it did not exist left in place", "CREATE", "held", "create table held (id integer);"),
		refuses("a table that takes the name of the index of a named UNIQUE constraint", "CREATE", "shed_key", "create table shed_key (id integer);"),
		refuses("a table that takes the name of the index of a UNIQUE constraint that ALTER TABLE adds", "CREATE", "pen_key", "create table pen_key (id integer);"),
		refuses("a table that takes the name of the sequence that an identity column names", "CREATE", "silo_ids", "create table silo_ids (id integer);"),
		{"control: a table of the name of the index of a constraint whose table was dropped", "create table coop_key (id integer);", nil, nil},
		{"control: a table of the name of the index of a constraint that ALTER TABLE drops", "create table awning_key (id integer);", nil, nil},
		refuses("a table that takes the name that a RENAME CONSTRAINT gives the index of a constraint", "CREATE", "barn_new", "create table barn_new (id integer);"),
		{"control: a table of the name that a RENAME CONSTRAINT takes away", "create table barn_old (id integer);", nil, nil},
		refuses("a table that takes the name that a RENAME CONSTRAINT gives a constraint with no index", "CREATE", "stable_rule", "create table stable_rule (id integer);"),
		{"control: a table of the name of the index of a constraint of a temporary table", "create table hutch_key (id integer);", nil, nil},
		refuses("a table that takes the name of the index of a constraint whose table was moved to public", "CREATE", "loft_key", "create table loft_key (id integer);"),
		refuses("a table that takes the name of an index that a DROP CONSTRAINT of a foreign key of that name keeps", "CREATE", "orders_customer_fk", "create table orders_customer_fk (id integer);"),
		refuses("a table that takes the name of an index that a RENAME CONSTRAINT of a foreign key of that name keeps", "CREATE", "orders_rep_fk", "create table orders_rep_fk (id integer);"),
		{"control: a table of the name of the index of a UNIQUE constraint that ALTER TABLE adds and drops on the table of those indexes", "create table orders_customer_key (id integer);", nil, nil},
		refuses("a table that takes the name of an index on a table in public whose name a RENAME CONSTRAINT on a temporary table gives a constraint with no index", "CREATE", "marker_by_id", "create table marker_by_id (id integer);"),
		{"control: a table of the name of an index on the temporary table of that RENAME CONSTRAINT", "create table tent_by_id (id integer);", nil, nil},
		{"control: a table of the name of a sequence in public that SEQUENCE NAME names for a table in another schema, which PostgreSQL links to the table of the same name in public, that a DROP of that table in public removes", "create table kiosk_ids (id integer);", nil, nil},
		refuses("a table that takes the name of a sequence in public that SEQUENCE NAME names for a table in another schema, which PostgreSQL links to the table of the same name in public, that a DROP of the table in the other schema keeps", "CREATE", "booth_ids", "create table booth_ids (id integer);"),
		refuses("a table that takes the name of a sequence in public that SEQUENCE NAME names for a table in another schema, which PostgreSQL links to the table of the same name in public, that a move of the table in the other schema to a third schema keeps", "CREATE", "forge_ids", "create table forge_ids (id integer);"),
		refuses("a table that takes the name of a sequence in public that SEQUENCE NAME names for a table in another schema, which PostgreSQL links to the table of the same name in public, that a rename of the table in the other schema keeps", "CREATE", "anvil_ids", "create table anvil_ids (id integer);"),
		{"control: a table of the name of a sequence in its table's schema that a DROP of the table removes", "create table lathe_ids (id integer);", nil, nil},
		refuses("a table that takes the name of an index that a DROP of a temporary index of that name keeps", "CREATE", "stall_by_id", "create table stall_by_id (id integer);"),
		{"control: a table of the name of a table that a second DROP removes after the DROP of a temporary table of that name", "create table yard (id integer);", nil, nil},
		refuses("a table that takes the name of a table that a DROP of a temporary table renamed to that name keeps", "CREATE", "veranda_new", "create table veranda_new (id integer);"),
		refuses("a table that takes the name of an index that a DROP of a temporary index whose table was renamed keeps", "CREATE", "lamp_by_id", "create table lamp_by_id (id integer);"),
		{"a hash index that takes the name claims", probe + "\n" + hashIndex, nil, []refusal{{"INDEX", hashIndex, takesName("claims")}}},
		{"a hash index created only if it does not exist that takes the name claims", probe + "\n" + hashIndexIfNotExists, nil, []refusal{{"INDEX", hashIndexIfNotExists, takesName("claims")}}},
		refuses("a PRIMARY KEY of a column that takes the name claims", "CREATE", "claims", "create table probe (token text constraint claims primary key);"),
		refuses("a UNIQUE constraint of a table that takes the name claims", "CREATE", "claims", "create table probe (token text, constraint claims unique (token));"),
		refuses("an EXCLUDE constraint that takes the name claims", "CREATE", "claims", "create table probe (token text, constraint claims exclude using hash (token with =));"),
		refuses("an identity column whose sequence takes the name claims", "CREATE", "claims", "create table probe (id bigint generated always as identity (sequence name claims));"),
		{"a UNIQUE constraint that ALTER TABLE adds that takes the name claims", probe + "\n" + addUnique, nil, []refusal{{"ALTER TABLE", addUnique, takesName("claims")}}},
		{"an identity column that ALTER TABLE adds whose sequence takes the name claims keeps its own reason", probe + "\n" + addIdentity, nil,
			[]refusal{{"ALTER TABLE", addIdentity, takesName("claims") + "; cannot classify migration statement"}}},
		{"a hash index that takes the name of an index", probe + "\n" + indexOfIndex, nil, []refusal{{"INDEX", indexOfIndex, takesName("claims_by_token")}}},
		{"a record that lists the finding accepts the index", probe + "\n" + hashIndex, [][2]string{{"INDEX", hashIndex}}, nil},
		{"control: a table and a hash index of new names", probe + "\ncreate index probe_token on probe using hash (token);", nil, nil},
		{"control: constraints, a sequence and an index of new names",
			"create table probe (id bigint generated always as identity (sequence name probe_ids), token text constraint probe_token primary key, constraint probe_unique unique (token));\n" +
				"create index probe_hash on probe using hash (token);", nil, nil},
		{"control: a hash index claims on a table that names public", "create table public.probe (token text);\ncreate index claims on public.probe using hash (token);", nil, nil},
		{"control: a temporary table with a PRIMARY KEY named claims", "create temp table probe (token text constraint claims primary key);", nil, nil},
		{"control: a hash index claims on a temporary table", "create temp table probe (token text);\ncreate index claims on probe using hash (token);", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(claimsReader)
			before[daemon+"/internal/store/migrations/20260101000000_previous.up.sql"] = previous
			gitRepository(t, before, map[string]string{recordedProbe: tc.sql + "\n"})
			var records []acceptedMigration
			if tc.listed != nil {
				var findings []string
				for _, listed := range tc.listed {
					findings = append(findings, listed[0]+" sha256:"+fileSum(listed[1]))
				}
				records = append(records, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(tc.sql + "\n"), previous: []string{commitAt(t, "HEAD~1")},
					findings: findings, reason: "the probe's audit"})
			}
			useRecords(t, records...)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			for _, listed := range tc.listed {
				if want := refusedAs(listed[0], listed[1]) + "\naccepted by record: the probe's audit\n"; !strings.Contains(out.String(), want) {
					t.Errorf("output = %q, want the record to accept %q", out.String(), want)
				}
			}
			if len(tc.refused) == 0 {
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
				return
			}
			assertRefusals(t, out.String(), err, tc.refused)
		})
	}
}

// TestAPreviousMigrationThatDoesNotParseFailsTheCheck runs check where a store migration of the previous
// release does not parse. previousNames cannot read the names that it leaves in public, so check fails
// and names the migration, and does not pass an unqualified create that it cannot judge. In the control
// the same migration parses, and check passes.
func TestAPreviousMigrationThatDoesNotParseFailsTheCheck(t *testing.T) {
	const previous = daemon + "/internal/store/migrations/20260101000000_previous.up.sql"
	for _, tc := range []struct{ name, sql, want string }{
		{"a previous migration that does not parse", "create table oops (;\n", "cannot parse previous migration " + previous},
		{"control: a previous migration that parses", "create table oops (id integer);\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(claimsReader)
			before[previous] = tc.sql
			gitRepository(t, before, map[string]string{recordedProbe: "create table probe_rows (id integer);\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("check = %v with output %q, want no refusal", err, out.String())
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("check = %v with output %q, want an error that holds %q", err, out.String(), tc.want)
			}
		})
	}
}

// TestATemporaryRelationEndsWithThePreviousMigrationThatMadeIt runs check where the previous release
// has two migrations. Each runs in its own session, which ends with DISCARD ALL, and that drops each
// temporary table with its indexes. The first makes an index lodge_key on a table of public, and a
// temporary index lodge_key. The second makes its own temporary index lodge_key and drops it with
// DROP INDEX lodge_key, which finds the one in pg_temp first, so public keeps its index, and a table
// lodge_key with no schema refuses. PostgreSQL agrees: after the two migrations, each in its own
// session, CREATE TABLE lodge_key fails with "relation "lodge_key" already exists". The same holds
// when the first migration makes no temporary index. A temporary table of the first migration is gone
// in the second too: a DROP TABLE of its name there drops the table of public, and a table of that
// name passes. So does a table of the name of an index of public that the second migration drops.
func TestATemporaryRelationEndsWithThePreviousMigrationThatMadeIt(t *testing.T) {
	const (
		first   = daemon + "/internal/store/migrations/20260101000000_previous.up.sql"
		second  = daemon + "/internal/store/migrations/20260101000100_previous_next.up.sql"
		lodge   = "create table lodge (id integer);\ncreate index lodge_key on lodge (id);\ncreate temp table lodge_scratch (id integer);\n"
		scratch = "create temp table lodge_scratch (id integer);\ncreate index lodge_key on lodge_scratch (id);\ndrop index lodge_key;\n"
		index   = "create table lodge_key (token text);"
	)
	for _, tc := range []struct {
		name, first, second, sql string
		refused                  []refusal
	}{
		{"a table that takes the name of an index of public, past a temporary index of that name in each migration",
			lodge + "create index lodge_key on lodge_scratch (id);\n", scratch, index, []refusal{{"CREATE", index, takesName("lodge_key")}}},
		{"control: a table that takes the name of an index of public, past a temporary index of that name in the second migration only",
			lodge, scratch, index, []refusal{{"CREATE", index, takesName("lodge_key")}}},
		{"control: a table of the name of an index of public that the second migration dropped",
			lodge, "drop index lodge_key;\n", index, nil},
		{"control: a table of the name of a table of public that the second migration dropped, past a temporary table of that name in the first",
			"create table kept (id integer);\ncreate temp table kept (id integer);\n", "drop table kept;\n", "create table kept (id integer);", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(claimsReader)
			before[first], before[second] = tc.first, tc.second
			gitRepository(t, before, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if len(tc.refused) == 0 {
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
				return
			}
			assertRefusals(t, out.String(), err, tc.refused)
		})
	}
}

// TestAnIndexOnTheNameOfAnEndedTemporaryTableRefuses runs check on a migration that makes a temporary
// table scratch, ends it, and then makes a hash index claims on scratch, with no schema, where the
// previous release has claims in public. Once a DROP TABLE, with no schema or in pg_temp, DISCARD TEMP
// or DISCARD ALL ends the temporary table, or a rename gives it another name, scratch names a table of
// another schema on the search path, such as one before public, where the index then hides the
// previous release's claims. So the index refuses with its finding. A DROP TABLE and a rename of a
// table refuse in any migration, with no finding, so there the migration refuses anyway; after a
// DISCARD that a record accepts, the index is its only refusal. In the controls the index is on a
// temporary table: one of the name that the rename gave, one that the migration makes again, one that
// a DROP of public.scratch or DISCARD PLANS leaves in place, and one that SET SCHEMA cannot move, as
// PostgreSQL moves no table out of pg_temp. The index refuses in none of them.
func TestAnIndexOnTheNameOfAnEndedTemporaryTableRefuses(t *testing.T) {
	const (
		previous = "create table claims (token text primary key);\n"
		temp     = "create temp table scratch (token text);\n"
		index    = "create index claims on scratch using hash (token);"
		renamed  = "create index claims on scratch_new using hash (token);"
		move     = "alter table scratch set schema side;"
	)
	for _, tc := range []struct {
		name, before, index string
		// listed holds the kind and the text of the statement whose finding a record lists.
		listed [][2]string
		// changes holds the refusals, with no finding, of a DROP TABLE or a rename of a table.
		changes []string
		// refuses says that the index refuses with its finding.
		refuses bool
	}{
		{"a hash index claims on the name of a temporary table that the migration dropped",
			temp + "drop table scratch;\n", index, nil, []string{"drops public.scratch"}, true},
		{"a hash index claims on the name of a temporary table that the migration dropped as pg_temp.scratch",
			temp + "drop table pg_temp.scratch;\n", index, nil, []string{"drops pg_temp.scratch"}, true},
		{"a hash index claims on the name of a temporary table that the migration renamed",
			temp + "alter table scratch rename to scratch_old;\n", index, nil, []string{`renames public.scratch to "scratch_old"`}, true},
		{"a hash index claims on the name of a temporary table that DISCARD TEMP ended",
			temp + "discard temp;\n", index, [][2]string{{"DISCARD", "discard temp;"}}, nil, true},
		{"a hash index claims on the name of a temporary table that DISCARD ALL ended",
			temp + "discard all;\n", index, [][2]string{{"DISCARD", "discard all;"}}, nil, true},
		{"control: a hash index claims on a temporary table by the name that a rename gave it",
			temp + "alter table scratch rename to scratch_new;\n", renamed, nil, []string{`renames public.scratch to "scratch_new"`}, false},
		{"control: a hash index claims on a temporary table that the migration made again after a DROP",
			temp + "drop table scratch;\n" + temp, index, nil, []string{"drops public.scratch"}, false},
		{"control: a hash index claims on a temporary table after a DROP of public.scratch",
			temp + "drop table public.scratch;\n", index, nil, []string{"drops public.scratch"}, false},
		{"control: a hash index claims on a temporary table after DISCARD PLANS",
			temp + "discard plans;\n", index, [][2]string{{"DISCARD", "discard plans;"}}, nil, false},
		{"control: a hash index claims on a temporary table after a SET SCHEMA of it",
			temp + move + "\n", index, [][2]string{{"ALTER OBJECT SCHEMA", move}}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.before + tc.index + "\n"
			before := maps.Clone(claimsReader)
			before[daemon+"/internal/store/migrations/20260101000000_previous.up.sql"] = previous
			gitRepository(t, before, map[string]string{recordedProbe: sql})
			var records []acceptedMigration
			if tc.listed != nil {
				var findings []string
				for _, listed := range tc.listed {
					findings = append(findings, listed[0]+" sha256:"+fileSum(listed[1]))
				}
				records = append(records, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql), previous: []string{commitAt(t, "HEAD~1")},
					findings: findings, reason: "the probe's audit"})
			}
			useRecords(t, records...)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			for _, listed := range tc.listed {
				if want := refusedAs(listed[0], listed[1]) + "\naccepted by record: the probe's audit\n"; !strings.Contains(out.String(), want) {
					t.Errorf("output = %q, want the record to accept %q", out.String(), want)
				}
			}
			var got string
			if err != nil {
				got = err.Error()
			}
			for _, change := range tc.changes {
				if !strings.Contains(got, change) {
					t.Errorf("check = %v with output %q, want the refusal %q", err, out.String(), change)
				}
			}
			switch {
			case tc.refuses:
				assertRefusals(t, out.String(), err, []refusal{{"INDEX", tc.index, takesName("claims")}})
			case strings.Contains(got, "INDEX sha256:"+fileSum(tc.index)):
				t.Errorf("check = %v with output %q, want no refusal of %q", err, out.String(), tc.index)
			case len(tc.changes) == 0 && err != nil:
				t.Errorf("check = %v with output %q, want no refusal", err, out.String())
			}
		})
	}
}

// TestTheStoreTablesOfTheShippedMigrationsAreNamesThePreviousReleaseHas runs check where the previous
// release holds every store migration this commit embeds. The store's CREATE TABLE IF NOT EXISTS
// claims, which names no schema, refuses, since the shipped migrations leave claims in public. A table
// of a new name passes, so the check reads each shipped migration. So does a table named
// pod_resumes_pause, an index that 20261115194357_project_pause made on pod_resumes, which
// 20261225235258_idle_release_removed drops.
func TestTheStoreTablesOfTheShippedMigrationsAreNamesThePreviousReleaseHas(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	before := maps.Clone(claimsReader)
	for _, m := range all {
		before[daemon+"/internal/store/migrations/"+m.Name] = m.SQL
	}
	const fresh = "create table if not exists probe_rows (token text);"
	const table = "create table if not exists claims (token text);"
	const index = "create table pod_resumes_pause (id integer);"
	gitRepository(t, before, map[string]string{recordedProbe: fresh + "\n"}, map[string]string{recordedProbe: table + "\n"}, map[string]string{recordedProbe: index + "\n"})
	useRecords(t)
	for _, tc := range []struct {
		name, at string
		refused  []refusal
	}{
		{"a table of a new name", "HEAD~2", nil},
		{"the store's claims", "HEAD~1", []refusal{{"CREATE", table, takesName("claims")}}},
		{"a table of the name of an index whose table a later migration drops", "HEAD", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := check(&out, "HEAD~3", tc.at, runStandalone)
			if len(tc.refused) == 0 {
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
				return
			}
			assertRefusals(t, out.String(), err, tc.refused)
		})
	}
}

// TestANameThePreviousDaemonGivesAtRunTimeRefuses runs check where the previous daemon's Go source
// builds indexes of claims at run time, as store.BuildClaimIndexes does, and no migration creates them.
// A CREATE TABLE with no schema of the name of each, which runtimeNames reads, refuses with its finding
// and two reasons. The first is that of a name that the previous release's migrations leave in public:
// in public it fails, or with IF NOT EXISTS does nothing, and where a schema comes before public it
// takes the name that the previous daemon drops with no schema when it finds an invalid leftover of the
// index. The second is that of a statement in another form, which follows. So does the name of an index
// that one string of the source creates and then drops, since the daemon can stop between the two, that
// of an index that one string creates on a table in another schema and then moves to public with its
// table, also after a rename of the table, where another string first creates an index of that name on
// another table, or that another string moves, also after the first string renames the table or drops
// it, since the daemon can stop between the two, and the name that a string creates after another
// statement, such as a DROP or a LOCK, and the names in the other forms that a string can take: an
// upper-case CREATE after white space, a + of constants, a CREATE in public, an ALTER ... RENAME TO,
// and an ALTER ... SET SCHEMA public. A CREATE INDEX on a table named with no schema refuses with both
// reasons too, and a statement in another form that gives such a name in public, a CREATE TABLE in
// public, with the second: on a database where the previous daemon has not run yet, such as a fresh
// one, the name is free, so the statement succeeds, and the daemon then runs without its index. So does
// a hash index of such a name on a table of public after the migration drops or renames a temporary
// table of the same name, which PostgreSQL then no longer finds first; the control is the temporary
// table and the index with no DROP or rename. The controls pass: a hash index of a new name, and one of
// the name of an index that the
// previous daemon builds on a temporary table that the migration creates, a table of a new name, one of
// a name that the source only drops, one of a name that only a test file of the source creates, one of
// a name that only a Go file under testdata creates, or only a Go file whose own name starts with _ or
// with a dot, which the go tool ignores, one of the name that the rename takes away, one of the name of
// an index whose renamed table no string moves to public, one of a name that a string creates in
// another schema, as a temporary table or as an index on one, and one of a name in a string that does
// not parse, which the check cannot read. So does a file that the go tool ignores and that is not Go:
// one under testdata, or under a directory whose name starts with _ or with a dot. A table whose named
// PRIMARY KEY, UNIQUE or EXCLUDE constraint, or whose identity column's SEQUENCE NAME, takes such a
// name refuses too, with both reasons where the table names no schema and with the second in public,
// also where an ALTER TABLE adds the constraint, and so does the name of the index of a PRIMARY KEY
// that a string creates, also on a table that the string then moves to public. A table in public of
// such a name whose UNIQUE constraint takes another gives both names in its reason, in order. Their
// controls pass: a PRIMARY KEY of a new name, a UNIQUE constraint of a new name on a table in public of
// such a name, whose reason gives that name alone, one of a temporary table, and one of a temporary
// table that a string creates. A previous daemon with no Go source, with only a test file, or with only
// a Go file under testdata, fails the check, which then cannot read these names, and so does a previous
// migration that does not parse, also where the Go source gives such names. A case says whether
// the previous release has the Go source, and the error that check fails with, if any.
func TestANameThePreviousDaemonGivesAtRunTimeRefuses(t *testing.T) {
	const previous = daemon + "/internal/store/migrations/20260101000000_previous.up.sql"
	const source = "package store\n\n" +
		"var claimIndexes = []struct{ name, build, drop string }{{\n" +
		"\tname:  \"claims_architect\",\n" +
		"\tbuild: `create index concurrently if not exists claims_architect on claims (tree) where role = 'architect'`,\n" +
		"\tdrop:  `drop index concurrently if exists claims_architect`,\n" +
		"}, {\n" +
		"\tname:  \"claims_release_stopped\",\n" +
		"\tbuild: `create index concurrently if not exists claims_release_stopped on claims (project) where release_stopped`,\n" +
		"\tdrop:  `drop index concurrently if exists claims_release_stopped`,\n" +
		"}}\n\n" +
		"const leftover = `drop index concurrently if exists claims_leftover`\n\n" +
		"const rebuild = `create index claims_rebuilt on claims (token); drop index claims_rebuilt`\n\n" +
		"const stage = `create index claims_staged_token on staging.claims_staged (token); alter table staging.claims_staged set schema public`\n\n" +
		"const redo = `drop index if exists claims_redo; create index claims_redo on claims (token)`\n\n" +
		"const locked = `lock table claims in share mode; create table claims_locked (id integer)`\n"
	form := func(decls ...string) map[string]string {
		return map[string]string{daemon + "/internal/store/forms.go": "package store\n\n" + strings.Join(decls, "\n\n") + "\n"}
	}
	spaced := form("const spaced = \"\\n\\t  CREATE INDEX claims_spaced ON claims (token)\"")
	joined := form("const indexStart = `create index `", "const indexName = `claims_joined`", "const joined = indexStart + indexName + ` on claims (token)`")
	rename := form("const rename = `alter index claims_old rename to claims_renamed`")
	const testOnly = "package store\n\nconst probe = `create table claims_probe (id integer)`\n"
	const notGo = "this is not Go\n"
	const noSource = "found no non-test Go source that the check reads in the previous daemon"
	const architect = "create table claims_architect (id integer);"
	const stopped = "create table if not exists claims_release_stopped (id integer);"
	const rebuilt = "create table claims_rebuilt (id integer);"
	const staged = "create table claims_staged_token (id integer);"
	const redo = "create table claims_redo (id integer);"
	const locked = "create table claims_locked (id integer);"
	const inPublic = "create table public.claims_architect (id integer);"
	const hashIndex = "create index claims_architect on claims using hash (token);"
	const scratchIndex = "create temp table claims_scratch (token text);\ncreate index claims_architect on claims_scratch using hash (token);"
	const droppedIndex = "create index claims_architect on claims_dropped using hash (id);"
	const dropped = "create temp table claims_dropped (id integer);\ndrop table claims_dropped;\n" + droppedIndex
	const renamedAway = "create temp table claims_dropped (id integer);\nalter table claims_dropped rename to claims_dropped_old;\n" + droppedIndex
	const keptScratch = "create temp table claims_dropped (id integer);\n" + droppedIndex
	droppedTable := map[string]string{previous: "create table claims (token text primary key);\ncreate table claims_dropped (id integer);\n"}
	const split = "create table claims_split_token (id integer);"
	const keyed = "create table t (id integer constraint claims_architect primary key);"
	const keyedInPublic = "create table public.t (id integer constraint claims_architect primary key);"
	const unique = "create table public.claim_release_stops (project text, constraint claims_release_stopped unique (project));"
	const both = "create table public.claims_architect (id integer constraint claims_release_stopped unique);"
	const one = "create table public.claims_architect (id integer constraint claims_architect_key unique);"
	const exclude = "create table public.t (token text, constraint claims_architect exclude using hash (token with =));"
	const identity = "create table public.t (id bigint generated always as identity (sequence name claims_architect));"
	const addUnique = "alter table public.t add constraint claims_architect unique (token);"
	table := func(name string) string { return "create table " + name + " (id integer);" }
	refuses := func(name string) []refusal { return []refusal{{"CREATE", table(name), createsRunTimeName(name)}} }
	for _, tc := range []struct {
		name, sql string
		source    bool
		refused   []refusal
		want      string
		extra     map[string]string
	}{
		{"a table of the name of an index that the previous daemon builds", architect, true, []refusal{{"CREATE", architect, createsRunTimeName("claims_architect")}}, "", nil},
		{"a table of the name of another index that it builds", stopped, true, []refusal{{"CREATE", stopped, createsRunTimeName("claims_release_stopped")}}, "", nil},
		{"a table of the name of an index that one string creates and then drops", rebuilt, true, []refusal{{"CREATE", rebuilt, createsRunTimeName("claims_rebuilt")}}, "", nil},
		{"a table of the name of an index that one string moves to public with its table", staged, true, []refusal{{"CREATE", staged, createsRunTimeName("claims_staged_token")}}, "", nil},
		{"a table of the name of an index that a string creates after a DROP", redo, true, []refusal{{"CREATE", redo, createsRunTimeName("claims_redo")}}, "", nil},
		{"a table of the name of an index that one string creates and another moves to public with its table", split, true,
			[]refusal{{"CREATE", split, createsRunTimeName("claims_split_token")}}, "",
			form("const splitIndex = `create index claims_split_token on staging.claims_split (token)`", "const splitMove = `alter table staging.claims_split set schema public`")},
		{"a table of the name of an index that two strings create on two tables, where the second moves its table to public", table("claims_cache_token"), true,
			refuses("claims_cache_token"), "",
			form("const cacheOld = `create index claims_cache_token on staging.cache_old (token)`",
				"const cacheNew = `create index claims_cache_token on staging.cache_new (token); alter table staging.cache_new set schema public`")},
		{"a table of the name of an index that one string creates on a table in another schema, then renames the table and moves it to public", table("claims_rn_idx"), true,
			refuses("claims_rn_idx"), "",
			form("const renameMove = `create table staging.claims_rn (id integer); create index claims_rn_idx on staging.claims_rn (id); alter table staging.claims_rn rename to claims_rn2; alter table staging.claims_rn2 set schema public`")},
		{"a table of the name of an index that one string creates on a table in another schema and then renames the table, and that another string moves to public with the renamed table", table("claims_mv_idx"), true,
			refuses("claims_mv_idx"), "",
			form("const renameOnly = `create index claims_mv_idx on staging.claims_mva (token); alter table staging.claims_mva rename to claims_mvb`", "const moveRenamed = `alter table staging.claims_mvb set schema public`")},
		{"a table of the name of an index that one string creates on a table in another schema and then drops with the table, and that another string moves to public with the table", table("claims_gone_idx"), true,
			refuses("claims_gone_idx"), "",
			form("const createDrop = `create index claims_gone_idx on staging.claims_gone (token); drop table staging.claims_gone`", "const moveGone = `alter table staging.claims_gone set schema public`")},
		{"control: a table of the name of an index that one string creates on a table in another schema and then renames the table, where another string moves another table to public", table("claims_st_idx"), true, nil, "",
			form("const renameStays = `create index claims_st_idx on staging.claims_sta (token); alter table staging.claims_sta rename to claims_stb`", "const moveOther = `alter table staging.claims_other set schema public`")},
		{"a table of the name of a table that a string creates after a LOCK", locked, true, []refusal{{"CREATE", locked, createsRunTimeName("claims_locked")}}, "", nil},
		{"a table in public of the name of an index that the previous daemon builds", inPublic, true, []refusal{{"CREATE", inPublic, takesRunTimeName("claims_architect")}}, "", nil},
		{"a table in public of the name of an index that the previous daemon builds, whose UNIQUE constraint takes the name of another", both, true,
			[]refusal{{"CREATE", both, takesRunTimeName("claims_architect") + "; " + takesRunTimeName("claims_release_stopped")}}, "", nil},
		{"control: a table in public of the name of an index that the previous daemon builds, whose UNIQUE constraint has a new name", one, true,
			[]refusal{{"CREATE", one, takesRunTimeName("claims_architect")}}, "", nil},
		{"a hash index of the name of an index that the previous daemon builds", hashIndex, true, []refusal{{"INDEX", hashIndex, createsRunTimeName("claims_architect")}}, "", nil},
		{"control: a hash index of a new name", "create index claims_other on claims using hash (token);", true, nil, "", nil},
		{"control: a hash index of the name of an index that the previous daemon builds, on a temporary table", scratchIndex, true, nil, "", nil},
		{"a hash index of the name of an index that the previous daemon builds, on a table in public after a DROP of a temporary table of its name", dropped, true,
			[]refusal{{"INDEX", droppedIndex, createsRunTimeName("claims_architect")}}, "", droppedTable},
		{"a hash index of the name of an index that the previous daemon builds, on a table in public after a rename of a temporary table of its name", renamedAway, true,
			[]refusal{{"INDEX", droppedIndex, createsRunTimeName("claims_architect")}}, "", droppedTable},
		{"control: a hash index of the name of an index that the previous daemon builds, on a temporary table of the name of a table in public", keptScratch, true, nil, "", droppedTable},
		{"a table whose PRIMARY KEY takes the name of an index that the previous daemon builds", keyed, true, []refusal{{"CREATE", keyed, createsRunTimeName("claims_architect")}}, "", nil},
		{"control: a table whose PRIMARY KEY has a name that the previous daemon does not use", "create table t (id integer constraint t_key primary key);", true, nil, "", nil},
		{"a table in public whose PRIMARY KEY takes the name of an index that the previous daemon builds", keyedInPublic, true,
			[]refusal{{"CREATE", keyedInPublic, takesRunTimeName("claims_architect")}}, "", nil},
		{"a table in public whose UNIQUE constraint takes the name of another index that it builds", unique, true, []refusal{{"CREATE", unique, takesRunTimeName("claims_release_stopped")}}, "", nil},
		{"a table in public whose EXCLUDE constraint takes the name of an index that the previous daemon builds", exclude, true, []refusal{{"CREATE", exclude, takesRunTimeName("claims_architect")}}, "", nil},
		{"a table in public whose identity column's sequence takes the name of an index that the previous daemon builds", identity, true,
			[]refusal{{"CREATE", identity, takesRunTimeName("claims_architect")}}, "", nil},
		{"a UNIQUE constraint that ALTER TABLE adds to a table in public that takes the name of an index that the previous daemon builds", "create table public.t (token text);\n" + addUnique, true,
			[]refusal{{"ALTER TABLE", addUnique, takesRunTimeName("claims_architect")}}, "", nil},
		{"control: a temporary table whose PRIMARY KEY takes the name of an index that the previous daemon builds", "create temp table t (id integer constraint claims_architect primary key);", true, nil, "", nil},
		{"a table of the name of the index of a PRIMARY KEY that a string creates", table("claims_keyed_pkey"), true, refuses("claims_keyed_pkey"), "",
			form("const keyed = `create table claims_keyed (id integer constraint claims_keyed_pkey primary key)`")},
		{"a table of the name of the index of a PRIMARY KEY that one string creates on a table in another schema and then moves to public with its table", table("claims_held_pkey"), true,
			refuses("claims_held_pkey"), "",
			form("const held = `create table staging.claims_held (id integer constraint claims_held_pkey primary key); alter table staging.claims_held set schema public`")},
		{"control: a table of the name of the index of a PRIMARY KEY of a temporary table that a string creates", table("claims_scratch_pkey"), true, nil, "",
			form("const scratchKeyed = `create temp table claims_scratch_keyed (id integer constraint claims_scratch_pkey primary key)`")},
		{"a table of the name that an upper-case CREATE after white space gives", table("claims_spaced"), true, refuses("claims_spaced"), "", spaced},
		{"a table of the name in a + of constants", table("claims_joined"), true, refuses("claims_joined"), "", joined},
		{"a table of a name that a string creates in public", table("claims_public"), true, refuses("claims_public"), "",
			form("const qualified = `create table public.claims_public (id integer)`")},
		{"a table of the name that an ALTER ... RENAME TO gives", table("claims_renamed"), true, refuses("claims_renamed"), "", rename},
		{"a table of the name of a table that an ALTER ... SET SCHEMA moves to public", table("claims_moved"), true, refuses("claims_moved"), "",
			form("const move = `alter table side.claims_moved set schema public`")},
		{"control: a table of the name that an ALTER ... RENAME TO takes away", table("claims_old"), true, nil, "", rename},
		{"control: a table of a name that a string creates in another schema", table("claims_side"), true, nil, "",
			form("const elsewhere = `create table side.claims_side (id integer)`")},
		{"control: a table of the name of a temporary table", table("claims_temporary"), true, nil, "",
			form("const temporary = `create temp table claims_temporary (id integer)`")},
		{"control: a table of the name of an index on a temporary table", table("claims_scratch_token"), true, nil, "",
			form("const scratch = `create temporary table claims_scratch (token text); create index claims_scratch_token on claims_scratch (token)`")},
		{"control: a table of a name in a string that does not parse", table("claims_template"), true, nil, "",
			form("const template = `create index claims_template on claims ({{.Column}})`")},
		{"control: a table of a new name", "create table probe_rows (id integer);", true, nil, "", nil},
		{"control: a table of a name that the source only drops", "create table claims_leftover (id integer);", true, nil, "", nil},
		{"control: a table of a name that only a test of the source creates", "create table claims_probe (id integer);", true, nil, "", nil},
		{"a previous migration that does not parse, where the Go source gives such names", "create table probe_rows (id integer);", true, nil,
			"cannot parse previous migration " + previous, map[string]string{previous: "create table oops (;\n"}},
		{"a previous daemon with no Go source", "create table probe_rows (id integer);", false, nil, noSource, nil},
		{"a previous daemon with only a test file", "create table probe_rows (id integer);", false, nil, noSource,
			map[string]string{daemon + "/internal/store/claim_indexes_test.go": testOnly}},
		{"a previous daemon with only a Go file under testdata", "create table probe_rows (id integer);", false, nil, noSource,
			map[string]string{daemon + "/internal/store/testdata/fixture.go": "package fixture\n\nconst fixture = `create table claims_testdata (id integer)`\n"}},
		{"control: a table of a name that only a Go file under testdata creates", "create table claims_testdata (id integer);", true, nil, "",
			map[string]string{daemon + "/internal/store/testdata/fixture.go": "package fixture\n\nconst fixture = `create table claims_testdata (id integer)`\n"}},
		{"control: a table of a name that only a Go file whose name starts with _ creates", "create table claims_underscore (id integer);", true, nil, "",
			map[string]string{daemon + "/internal/store/_x.go": "package store\n\nconst underscore = `create table claims_underscore (id integer)`\n"}},
		{"control: a table of a name that only a Go file whose name starts with a dot creates", "create table claims_dotfile (id integer);", true, nil, "",
			map[string]string{daemon + "/internal/store/.x.go": "package store\n\nconst dotfile = `create table claims_dotfile (id integer)`\n"}},
		{"control: a file under testdata that is not Go", "create table probe_rows (id integer);", true, nil, "",
			map[string]string{daemon + "/internal/store/testdata/notgo.go": notGo}},
		{"control: a file under a directory whose name starts with _ that is not Go", "create table probe_rows (id integer);", true, nil, "",
			map[string]string{daemon + "/internal/store/_scratch/notgo.go": notGo}},
		{"control: a file under a directory whose name starts with a dot that is not Go", "create table probe_rows (id integer);", true, nil, "",
			map[string]string{daemon + "/internal/store/.scratch/notgo.go": notGo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]string{previous: "create table claims (token text primary key);\n"}
			if tc.source {
				maps.Copy(before, claimsReader)
				before[daemon+"/internal/store/claim_indexes.go"] = source
				before[daemon+"/internal/store/claim_indexes_test.go"] = testOnly
			}
			maps.Copy(before, tc.extra)
			gitRepository(t, before, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			switch {
			case tc.want != "":
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("check = %v with output %q, want an error that holds %q", err, out.String(), tc.want)
				}
			case len(tc.refused) == 0:
				if err != nil {
					t.Errorf("check = %v with output %q, want no refusal", err, out.String())
				}
			default:
				assertRefusals(t, out.String(), err, tc.refused)
			}
		})
	}
}

// TestARenameOrAMoveToANameThePreviousDaemonGivesAtRunTimeRefusesForIt runs check where the previous
// daemon's Go source builds the index claims_architect at run time, on a migration that renames a table
// or an index to that name, or moves a table of that name to public with ALTER ... SET SCHEMA public,
// or renames a constraint of a table in public to that name, which PostgreSQL gives the index of a
// PRIMARY KEY, UNIQUE or EXCLUDE constraint too. Each statement refuses for its own reason too, so the
// test wants its refusal to hold the reason of a name that the previous daemon gives at run time. Their
// controls, the same statements with a new name, refuse without that reason. A case gives the name
// whose reason its refusal holds, or none.
func TestARenameOrAMoveToANameThePreviousDaemonGivesAtRunTimeRefusesForIt(t *testing.T) {
	const previous = daemon + "/internal/store/migrations/20260101000000_previous.up.sql"
	const source = "package store\n\nconst build = `create index concurrently if not exists claims_architect on claims (token)`\n"
	for _, tc := range []struct {
		name, sql string
		gives     string
	}{
		{"a rename of a table", "create table probe (id integer);\nalter table probe rename to claims_architect;", "claims_architect"},
		{"control: a rename of a table to a new name", "create table probe (id integer);\nalter table probe rename to probe_renamed;", ""},
		{"a rename of an index", "create index probe_by_token on claims using hash (token);\nalter index probe_by_token rename to claims_architect;", "claims_architect"},
		{"control: a rename of an index to a new name", "create index probe_by_token on claims using hash (token);\nalter index probe_by_token rename to probe_renamed;", ""},
		{"a move of a table to public", "alter table side.claims_architect set schema public;", "claims_architect"},
		{"control: a move of a table of a new name to public", "alter table side.probe_moved set schema public;", ""},
		{"a rename of a constraint", "create table public.probe (id integer constraint probe_key unique);\nalter table public.probe rename constraint probe_key to claims_architect;", "claims_architect"},
		{"control: a rename of a constraint to a new name", "create table public.probe (id integer constraint probe_key unique);\nalter table public.probe rename constraint probe_key to probe_unique;", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(claimsReader)
			before[previous] = "create table claims (token text primary key);\n"
			before[daemon+"/internal/store/claim_indexes.go"] = source
			gitRepository(t, before, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			switch {
			case tc.gives != "" && (err == nil || !strings.Contains(err.Error(), takesRunTimeName(tc.gives))):
				t.Errorf("check = %v with output %q, want a refusal that holds %q", err, out.String(), takesRunTimeName(tc.gives))
			case tc.gives == "" && err != nil && strings.Contains(err.Error(), "a name that the previous daemon gives at run time"):
				t.Errorf("check = %v with output %q, want no refusal for a name that the previous daemon gives at run time", err, out.String())
			}
		})
	}
}

// TestACheckAfterARefusedStatementTakesTheFindingOfAStatementThatCreatesElsewhere runs check on a
// migration whose DO block comes before an ALTER TABLE that adds a serial column and a column with a
// CHECK that the evaluator cannot decide. After the DO block, an audit of the ALTER TABLE's finding
// decides the CHECK. On a table of a role schema, the ALTER TABLE refuses with that finding for the
// sequence it creates there, so its refusal names the CHECK too, and a record that lists the findings
// of both statements accepts the migration. The control, the same ALTER TABLE on a table of public,
// refuses for the CHECK alone, with the same finding, and the same record accepts it.
func TestACheckAfterARefusedStatementTakesTheFindingOfAStatementThatCreatesElsewhere(t *testing.T) {
	const do = "do $$ begin end $$;"
	after := func(schema string) string {
		return "adds a CHECK constraint to " + schema + ".probe.links_seq after the refused statement DO sha256:" + fileSum(do) + ", which can change how PostgreSQL reads the CHECK"
	}
	for _, tc := range []struct {
		name, schema string
		// refused is the refusal that check prints for the ALTER TABLE alter under no record.
		refused func(alter string) string
	}{
		{"a serial column on a table of a role schema", "legion", func(alter string) string {
			return shadows("the sequence of legion.probe.id") + "; the statement also " + after("legion") + ": " + refusedAs("ALTER TABLE", alter)
		}},
		{"control: a serial column on a table of public", "public", func(alter string) string {
			return after("public") + "\nrecord finding: ALTER TABLE sha256:" + fileSum(alter)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alter := "alter table " + tc.schema + ".probe add column id serial, add column links_seq bigint not null default 0 check (links_seq >= abs(-1));"
			sql := do + "\n" + alter + "\n"
			gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
			useRecords(t)
			var out strings.Builder
			if err := check(&out, "HEAD~1", "HEAD", runStandalone); err == nil || !strings.Contains(err.Error(), tc.refused(alter)) {
				t.Errorf("check under no record = %v with output %q, want the refusal %q", err, out.String(), tc.refused(alter))
			}
			useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql), previous: []string{commitAt(t, "HEAD~1")},
				findings: []string{"DO sha256:" + fileSum(do), "ALTER TABLE sha256:" + fileSum(alter)}, reason: "the probe's audit"})
			out.Reset()
			if err := check(&out, "HEAD~1", "HEAD", runStandalone); err != nil {
				t.Errorf("check under a record of both findings = %v with output %q, want no refusal", err, out.String())
			}
		})
	}
}

// TestTheCheckPrintsTheNamesThePreviousDaemonGivesAtRunTime runs check on a migration of a new name,
// where the previous daemon's Go source builds two indexes at run time and where it builds none, and on
// a migration that takes one of those names, which refuses. It wants the output to list the names that
// the check read from the source, or none, also where the check refuses, which is where a reviewer needs
// the list.
func TestTheCheckPrintsTheNamesThePreviousDaemonGivesAtRunTime(t *testing.T) {
	const previous = daemon + "/internal/store/migrations/20260101000000_previous.up.sql"
	const indexes = "package store\n\n" +
		"const architect = `create index concurrently if not exists claims_architect on claims (tree)`\n\n" +
		"const stopped = `create index concurrently if not exists claims_release_stopped on claims (project)`\n"
	two := map[string]string{daemon + "/internal/store/claim_indexes.go": indexes}
	const read = "Daemon rollback check read 2 names that the previous daemon's Go source gives in public at run time: claims_architect, claims_release_stopped\n"
	for _, tc := range []struct {
		name    string
		source  map[string]string
		sql     string
		refuses bool
		want    string
	}{
		{"two indexes", two, "create table probe_rows (id integer);", false, read},
		{"none", nil, "create table probe_rows (id integer);", false,
			"Daemon rollback check read 0 names that the previous daemon's Go source gives in public at run time: none\n"},
		{"two indexes and a migration that takes one of their names", two, "create table claims_architect (id integer);", true, read},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]string{previous: "create table claims (token text primary key);\n"}
			maps.Copy(before, claimsReader)
			maps.Copy(before, tc.source)
			gitRepository(t, before, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if (err != nil) != tc.refuses {
				t.Fatalf("check = %v with output %q, want a refusal: %t", err, out.String(), tc.refuses)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output = %q, want it to hold %q", out.String(), tc.want)
			}
		})
	}
}

// TestTheCheckReadsTheNamesOfTheClaimIndexesThatTheStoreBuilds runs runtimeNames on the store package's
// own Go source, less its tests and the files that the check drops (ignoredByGo), and wants among the
// names it reads each name that a name field of claim_indexes.go gives an index of claims. It folds
// each name field as the check folds a string, so a name from a constant counts too, and fails when a
// name field is not a constant string, since it could not want that name. A change that builds those
// statements in a way the check cannot read, such as with fmt.Sprintf, then fails here, and not one
// release later.
func TestTheCheckReadsTheNamesOfTheClaimIndexesThatTheStoreBuilds(t *testing.T) {
	const store = "../../internal/store"
	files, err := filepath.Glob(filepath.Join(store, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || ignoredByGo(filepath.Base(file)) {
			continue
		}
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		sources[daemon+"/internal/store/"+filepath.Base(file)] = string(content)
	}
	fileset := token.NewFileSet()
	var parsed []*ast.File
	var indexes *ast.File
	for _, path := range slices.Sorted(maps.Keys(sources)) {
		file, err := parser.ParseFile(fileset, path, sources[path], parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s of the store: %v", path, err)
		}
		parsed = append(parsed, file)
		if path == daemon+"/internal/store/claim_indexes.go" {
			indexes = file
		}
	}
	if indexes == nil {
		t.Fatalf("found no claim_indexes.go among the %d Go files in %s", len(sources), store)
	}
	info := types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	config := types.Config{Error: func(error) {}}
	_, _ = config.Check("store", fileset, parsed, &info)
	var want []string
	ast.Inspect(indexes, func(node ast.Node) bool {
		field, ok := node.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if key, ok := field.Key.(*ast.Ident); ok && key.Name == "name" {
			name := staticString(field.Value, &info)
			if name == "" {
				t.Fatalf("claim_indexes.go of the store gives an index a name at %s that is not a constant string, so this test cannot want it", fileset.Position(field.Pos()))
			}
			want = append(want, name)
		}
		return true
	})
	if len(want) == 0 {
		t.Fatalf("claim_indexes.go of the store gives no index a name by a name field, so this test reads no name to want")
	}
	found, err := daemonStrings(sources)
	if err != nil {
		t.Fatal(err)
	}
	names := runtimeNames(found)
	for _, name := range want {
		if !names[name] {
			t.Errorf("runtimeNames of the store's Go source = %v; want it to hold %s, the name that claim_indexes.go gives an index of claims", slices.Sorted(maps.Keys(names)), name)
		}
	}
}
