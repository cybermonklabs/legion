//go:build cgo

package main

import (
	"maps"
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

func takesName(name string) string {
	return "creates " + name + " with no schema, a name that the previous release has in public, where the statement fails or does nothing, so it takes effect only in a schema before public on the search path \"$user\", public, where it hides the previous release's " + name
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
// puts there too, also one USING INDEX that names the constraint, which renames the index, and a table
// of public whose identity column names its sequence in another schema. A constraint USING INDEX with
// no name creates no index, and refuses there only as a constraint.
// The same statements on a table of public, on a table named with no schema, or on a temporary table
// pass, as do a column that has no sequence and a sequence that SEQUENCE NAME puts in public; an added
// PRIMARY KEY or UNIQUE constraint there refuses only as a constraint that can reject an earlier write,
// with no finding, and not for its schema. No control prints a finding.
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
	const namedUsingIndex = "alter table legion.probe add constraint probe_key primary key using index probe_token_idx;"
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
		{"a PRIMARY KEY added with a name USING INDEX to a table of a role schema", namedUsingIndex,
			[]refusal{{"ALTER TABLE", namedUsingIndex, shadows("index probe_key on legion.probe")}}, ""},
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
		{"control: a PRIMARY KEY with no name added USING INDEX to a table of a role schema refuses only as a constraint",
			"alter table legion.probe add primary key using index probe_token_idx;", nil, "adds a PRIMARY KEY constraint to legion.probe"},
		{"control: a UNIQUE constraint with no name added USING INDEX to a table of a role schema refuses only as a constraint",
			"alter table legion.probe add unique using index probe_token_idx;", nil, "adds a UNIQUE constraint to legion.probe"},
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
				if (err != nil && strings.Contains(err.Error(), "record finding:")) || strings.Contains(out.String(), "record finding:") {
					t.Errorf("check = %v with output %q, want no finding", err, out.String())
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
// table of a name that the previous release dropped, and one of a name it renamed a table from.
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
// not exist, whose name a table had, leaves that table in place when its own table is dropped. Names
// collide as in PostgreSQL, which keeps relations apart from types and gives each relation but an
// index or a sequence a row type: an index of the name of an enum passes, and so does an enum of the
// name of an index or a sequence, while a table and an enum, or an index and a sequence, refuse for
// each other's name. An index that has the name of an enum adds its name too. A temporary enum hides
// no table: a DROP or a rename of the table's name past it drops or renames the table in public.
// DISCARD TEMP and DISCARD ALL end each temporary table, so a later DROP of its name drops the table
// in public; DISCARD PLANS ends none. In the migration, a temporary table stops counting once a DROP
// of its name, or DISCARD TEMP or DISCARD ALL, ends it: an index claims on a table of its name then
// refuses, also after a rename of the temporary table, and so does one on a table of the name of a
// temporary enum. A temporary table created as a query counts too, and DISCARD PLANS keeps one: an
// index claims on either passes. A name that the migration drops or renames away leaves public, so an
// index re-created under its name passes, and so do an identity column's sequence and an enum of a name
// the migration dropped. A DROP in another schema, or of a temporary namesake, leaves the name.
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
		"create table foo_rel (id integer);\n" +
		"create type pg_temp.foo_rel as enum ('a');\n" +
		"alter table foo_rel rename to bar_rel;\n" +
		"create table gone_rel (id integer);\n" +
		"create type pg_temp.gone_rel as enum ('a');\n" +
		"drop table gone_rel;\n" +
		"create type kind_state as enum ('a');\n" +
		"create table kind_host (id integer);\n" +
		"create index kind_state on kind_host (id);\n" +
		"create table cleared (id integer);\n" +
		"create temp table cleared (id integer);\n" +
		"discard temp;\n" +
		"drop table cleared;\n" +
		"create table cleared_all (id integer);\n" +
		"create temp table cleared_all (id integer);\n" +
		"discard all;\n" +
		"drop table cleared_all;\n" +
		"create table planned (id integer);\n" +
		"create temp table planned (id integer);\n" +
		"discard plans;\n" +
		"drop table planned;\n"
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
	const indexOfSequence = "create index claim_numbers on probe using hash (token);"
	const indexOfBoth = "create index kind_state on probe using hash (token);"
	const tempProbe = "create temp table probe (token text);"
	const tempProbeAsQuery = "create temp table probe as select 'a'::text as token;"
	const dropIndex = "drop index claims_by_token;"
	const dropSideIndex = "drop index if exists side.claims_by_token;"
	const renameIndex = "alter index claims_by_token rename to claims_by_token_old;"
	const dropSequence = "drop sequence claim_numbers;"
	const dropType = "drop type claim_state;"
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
		{"control: a table of the name of a table dropped after DISCARD TEMP ended its temporary namesake", "create table cleared (id integer);", nil, nil},
		{"control: a table of the name of a table dropped after DISCARD ALL ended its temporary namesake", "create table cleared_all (id integer);", nil, nil},
		refuses("a table that takes the name of a table whose temporary namesake DISCARD PLANS keeps", "CREATE", "planned", "create table planned (id integer);"),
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
		{"control: a hash index of the name of an enum", probe + "\ncreate index claim_state on probe using hash (token);", nil, nil},
		{"control: an enum of the name of an index", "create type claims_by_token as enum ('a');", nil, nil},
		{"control: an enum of the name of a sequence", "create type claim_numbers as enum ('a');", nil, nil},
		refuses("a table that takes the name of an enum", "CREATE", "claim_state", "create table claim_state (id integer);"),
		refuses("an enum that takes the name of a table", "CREATE ENUM", "claims", "create type claims as enum ('a');"),
		{"a hash index that takes the name of a sequence", probe + "\n" + indexOfSequence, nil, []refusal{{"INDEX", indexOfSequence, takesName("claim_numbers")}}},
		{"a hash index that takes the name of an index that has the name of an enum", probe + "\n" + indexOfBoth, nil, []refusal{{"INDEX", indexOfBoth, takesName("kind_state")}}},
		refuses("a table that takes the name a table was renamed to past a temporary enum of its old name", "CREATE", "bar_rel", "create table bar_rel (id integer);"),
		{"control: a table of the name a table was renamed from past a temporary enum of that name", "create table foo_rel (id integer);", nil, nil},
		{"control: a table of the name of a table dropped past a temporary enum of its name", "create table gone_rel (id integer);", nil, nil},
		{"a hash index that takes the name claims on a table of the name of a temporary table that a DROP ended",
			tempProbe + "\ndrop table probe;\n" + probe + "\n" + hashIndexIfNotExists, nil, []refusal{{"INDEX", hashIndexIfNotExists, takesName("claims")}}},
		{"a hash index that takes the name claims on a table of the name of a temporary table that was renamed",
			tempProbe + "\nalter table probe rename to scratch;\n" + probe + "\n" + hashIndexIfNotExists, nil, []refusal{{"INDEX", hashIndexIfNotExists, takesName("claims")}}},
		{"a hash index that takes the name claims on a table of the name of a temporary table that DISCARD TEMP ended",
			tempProbe + "\ndiscard temp;\n" + probe + "\n" + hashIndexIfNotExists, [][2]string{{"DISCARD", "discard temp;"}}, []refusal{{"INDEX", hashIndexIfNotExists, takesName("claims")}}},
		{"a hash index that takes the name claims on a table of the name of a temporary table that DISCARD ALL ended",
			tempProbe + "\ndiscard all;\n" + probe + "\n" + hashIndexIfNotExists, [][2]string{{"DISCARD", "discard all;"}}, []refusal{{"INDEX", hashIndexIfNotExists, takesName("claims")}}},
		{"control: a hash index claims on a temporary table after DISCARD PLANS",
			tempProbe + "\ndiscard plans;\n" + hashIndex, [][2]string{{"DISCARD", "discard plans;"}}, nil},
		{"control: a hash index claims on a temporary table created as a query",
			tempProbeAsQuery + "\n" + hashIndex, [][2]string{{"CREATE TABLE AS", tempProbeAsQuery}}, nil},
		{"control: a hash index of the name of an index that the migration dropped", probe + "\n" + dropIndex + "\n" + indexOfIndex, [][2]string{{"DROP", dropIndex}}, nil},
		{"control: a hash index of the name of an index that the migration renamed", probe + "\n" + renameIndex + "\n" + indexOfIndex, [][2]string{{"RENAME", renameIndex}}, nil},
		{"control: an identity column whose sequence has the name of a sequence that the migration dropped",
			dropSequence + "\ncreate table probe (id bigint generated always as identity (sequence name claim_numbers));", [][2]string{{"DROP", dropSequence}}, nil},
		{"control: an enum of the name of an enum that the migration dropped", dropType + "\n" + enum, [][2]string{{"DROP", dropType}}, nil},
		{"a hash index that takes the name of an index that the migration dropped only in another schema", probe + "\n" + dropSideIndex + "\n" + indexOfIndex,
			[][2]string{{"DROP", dropSideIndex}}, []refusal{{"INDEX", indexOfIndex, takesName("claims_by_token")}}},
		{"a table that takes the name claims after a DROP of its temporary namesake", "create temp table claims (token text);\ndrop table claims;\n" + table, nil,
			[]refusal{{"CREATE", table, takesName("claims")}}},
		{"a hash index that takes the name claims on a table of the name of a temporary enum",
			"create type pg_temp.probe as enum ('a');\n" + probe + "\n" + hashIndex, nil, []refusal{{"INDEX", hashIndex, takesName("claims")}}},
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

// TestAnEarlierNewMigrationCanFreeANameOfThePreviousRelease runs check on two new migrations. The first
// drops the index claims_by_token of the previous release, with a record of its DROP. The second creates
// an index of that name on a new table named with no schema, which PostgreSQL then creates in public,
// so it passes. In the control, the first drops the index only in another schema, and the second's
// index refuses for the name.
func TestAnEarlierNewMigrationCanFreeANameOfThePreviousRelease(t *testing.T) {
	const previous = "create table claims (token text primary key);\ncreate index claims_by_token on claims (token);\n"
	const create = "create index claims_by_token on probe using hash (token);"
	earlier := daemon + "/internal/store/migrations/20980101000000_earlier.up.sql"
	for _, tc := range []struct {
		name, drop string
		refused    []refusal
	}{
		{"an index of the name of an index that an earlier new migration dropped", "drop index claims_by_token;", nil},
		{"control: an index of the name of an index that an earlier new migration dropped only in another schema", "drop index if exists side.claims_by_token;",
			[]refusal{{"INDEX", create, takesName("claims_by_token")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(claimsReader)
			before[daemon+"/internal/store/migrations/20260101000000_previous.up.sql"] = previous
			gitRepository(t, before, map[string]string{earlier: tc.drop + "\n", recordedProbe: "create table probe (token text);\n" + create + "\n"})
			useRecords(t, acceptedMigration{version: 20980101000000, path: earlier, fileSHA256: fileSum(tc.drop + "\n"), previous: []string{commitAt(t, "HEAD~1")},
				findings: []string{"DROP sha256:" + fileSum(tc.drop)}, reason: "the drop's audit"})
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if want := refusedAs("DROP", tc.drop) + "\naccepted by record: the drop's audit\n"; !strings.Contains(out.String(), want) {
				t.Errorf("output = %q, want the record to accept %q", out.String(), want)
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
// previous release's claims. So the index refuses with its finding, and it is the migration's only
// refusal: the DROP or the rename of the migration's own temporary table changes only pg_temp, and a
// DISCARD refuses with a finding that a record lists. In the controls the index is on a temporary
// table: one of the name that the rename gave, one that the migration makes again, one that a DROP of
// public.scratch or DISCARD PLANS leaves in place, and one that SET SCHEMA cannot move, as PostgreSQL
// moves no table out of pg_temp. The index refuses in none of them, and the DROP of public.scratch
// refuses as a DROP of public's table.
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
		listed  [][2]string
		changes []string
		// refuses says that the index refuses with its finding.
		refuses bool
	}{
		{"a hash index claims on the name of a temporary table that the migration dropped",
			temp + "drop table scratch;\n", index, nil, nil, true},
		{"a hash index claims on the name of a temporary table that the migration dropped as pg_temp.scratch",
			temp + "drop table pg_temp.scratch;\n", index, nil, nil, true},
		{"a hash index claims on the name of a temporary table that the migration renamed",
			temp + "alter table scratch rename to scratch_old;\n", index, nil, nil, true},
		{"a hash index claims on the name of a temporary table that DISCARD TEMP ended",
			temp + "discard temp;\n", index, [][2]string{{"DISCARD", "discard temp;"}}, nil, true},
		{"a hash index claims on the name of a temporary table that DISCARD ALL ended",
			temp + "discard all;\n", index, [][2]string{{"DISCARD", "discard all;"}}, nil, true},
		{"control: a hash index claims on a temporary table by the name that a rename gave it",
			temp + "alter table scratch rename to scratch_new;\n", renamed, nil, nil, false},
		{"control: a hash index claims on a temporary table that the migration made again after a DROP",
			temp + "drop table scratch;\n" + temp, index, nil, nil, false},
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
			if len(tc.changes) == 0 && (strings.Contains(got, "drops ") || strings.Contains(got, "renames ")) {
				t.Errorf("check = %v with output %q, want no refusal of a DROP or a rename", err, out.String())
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

// TestAPartialIndexAfterADropIfExistsOfItsNameRefusesOnlyForItsPredicate runs check on the shape of the
// store migration 20261229185645_outbox_pause_due_merge_uncertain: a DROP INDEX IF EXISTS, with no
// schema, of an index of the previous release, and then a partial index of that name on the previous
// release's table, with a record of the DROP. The DROP finds the index in public and drops it, and the
// CREATE INDEX then makes the new one in public, so the index refuses for its WHERE predicate alone,
// not for its name. In the control the DROP names another schema, public keeps the index, and the
// index refuses for its name too.
func TestAPartialIndexAfterADropIfExistsOfItsNameRefusesOnlyForItsPredicate(t *testing.T) {
	const (
		previous = "create table claims (token text primary key);\ncreate index claims_by_token on claims (token);\n"
		create   = "create index claims_by_token on claims (token) where token <> '';"
	)
	predicate := "index claims_by_token on public.claims has a WHERE predicate"
	for _, tc := range []struct {
		name, drop string
		shadow     bool
	}{
		{"a partial index after DROP INDEX IF EXISTS of its name", "drop index if exists claims_by_token;", false},
		{"control: a partial index after DROP INDEX IF EXISTS of its name in another schema", "drop index if exists side.claims_by_token;", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.drop + "\n" + create + "\n"
			before := maps.Clone(claimsReader)
			before[daemon+"/internal/store/migrations/20260101000000_previous.up.sql"] = previous
			gitRepository(t, before, map[string]string{recordedProbe: sql})
			useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql), previous: []string{commitAt(t, "HEAD~1")},
				findings: []string{"DROP sha256:" + fileSum(tc.drop)}, reason: "the drop's audit"})
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if want := refusedAs("DROP", tc.drop) + "\naccepted by record: the drop's audit\n"; !strings.Contains(out.String(), want) {
				t.Errorf("output = %q, want the record to accept %q", out.String(), want)
			}
			reason := predicate
			if tc.shadow {
				reason = takesName("claims_by_token") + "; " + predicate
			}
			assertRefusals(t, out.String(), err, []refusal{{"INDEX", create, reason}})
			if shadowed := err != nil && strings.Contains(err.Error(), takesName("claims_by_token")); shadowed != tc.shadow {
				t.Errorf("check = %v with output %q, want the reason %q: %v", err, out.String(), takesName("claims_by_token"), tc.shadow)
			}
		})
	}
}

// TestADropOrRenameOfTheMigrationsOwnTemporaryRelationPasses runs check on a migration that makes a
// temporary table or view claims, where the previous release reads claims.token, and then drops or
// renames it, or drops or renames a column of it. Named with no schema or in pg_temp, the statement
// finds the migration's own temporary relation, which the previous release cannot read and which ends
// with the session, so it passes. In the controls the DROP finds public's claims and refuses, with no
// finding: a DROP of public.claims, one with no temporary claims, a second DROP after the first ended
// the temporary table, one after DISCARD TEMP, one after a rename of the temporary table, and one past
// a temporary enum claims, which is no relation; and a DROP of the column of public.claims, and one
// with no temporary claims.
func TestADropOrRenameOfTheMigrationsOwnTemporaryRelationPasses(t *testing.T) {
	const (
		temp    = "create temp table claims (token text);\n"
		dropped = "drops public.claims"
	)
	for _, tc := range []struct {
		name, sql string
		listed    [][2]string
		refused   string
	}{
		{"a DROP of the migration's temporary table", temp + "drop table claims;", nil, ""},
		{"a DROP of the migration's temporary table as pg_temp.claims", temp + "drop table pg_temp.claims;", nil, ""},
		{"a rename of the migration's temporary table", temp + "alter table claims rename to claims_old;", nil, ""},
		{"a rename of a column of the migration's temporary table", temp + "alter table claims rename column token to token_old;", nil, ""},
		{"a DROP of a column of the migration's temporary table", temp + "alter table claims drop column token;", nil, ""},
		{"a DROP CASCADE of a column of the migration's temporary table", temp + "alter table claims drop column token cascade;", nil, ""},
		{"a DROP of the migration's temporary view", "create temp view claims as select 'a'::text as token;\ndrop view claims;", nil, ""},
		{"control: a DROP of public.claims past the migration's temporary table", temp + "drop table public.claims;", nil, dropped},
		{"control: a DROP of claims with no temporary table", "drop table claims;", nil, dropped},
		{"control: a second DROP of claims after the first ended the temporary table", temp + "drop table claims;\ndrop table claims;", nil, dropped},
		{"control: a DROP of claims after DISCARD TEMP ended the temporary table", temp + "discard temp;\ndrop table claims;", [][2]string{{"DISCARD", "discard temp;"}}, dropped},
		{"control: a DROP of claims after a rename of the temporary table", temp + "alter table claims rename to claims_old;\ndrop table claims;", nil, dropped},
		{"control: a DROP of claims past a temporary enum claims", "create type pg_temp.claims as enum ('a');\ndrop table claims;", nil, dropped},
		{"control: a DROP of the column of public.claims past the migration's temporary table", temp + "alter table public.claims drop column token;", nil, "drops public.claims.token"},
		{"control: a DROP of the column of claims with no temporary table", "alter table claims drop column token;", nil, "drops public.claims.token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.sql + "\n"
			gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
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
			switch {
			case tc.refused == "" && err != nil:
				t.Errorf("check = %v with output %q, want no refusal", err, out.String())
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Errorf("check = %v with output %q, want the refusal %q", err, out.String(), tc.refused)
			}
		})
	}
}

// TestADropOfTheMigrationsTemporaryTableBesideAPublicTableRefusesForThePublicTableAlone runs check on
// a migration that makes a temporary table scratch and then drops claims and scratch in one DROP
// TABLE, in each order. The DROP finds public's claims, which the previous release reads, and the
// migration's own scratch, so it refuses once, as a DROP of public.claims, and names no other table.
func TestADropOfTheMigrationsTemporaryTableBesideAPublicTableRefusesForThePublicTableAlone(t *testing.T) {
	const temp = "create temp table scratch (token text);\n"
	for _, drop := range []string{"drop table claims, scratch;", "drop table scratch, claims;"} {
		t.Run(drop, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: temp + drop + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if err == nil {
				t.Fatalf("check passed with output %q, want the refusal %q", out.String(), "drops public.claims")
			}
			if got := err.Error(); !strings.Contains(got, "drops public.claims") || strings.Count(got, "drops ") != 1 {
				t.Errorf("check = %v with output %q, want one refusal of a DROP, %q", err, out.String(), "drops public.claims")
			}
		})
	}
}

// TestATransactionStatementRefusesWithNoFindingARecordCanList runs check on a migration with a
// transaction statement, under a record that lists the finding of each one. The migration runner
// applies each migration in one transaction, and a ROLLBACK TO SAVEPOINT, a ROLLBACK, or a COMMIT of an
// ON COMMIT DROP table ends the migration's temporary table claims before the DROP, which then drops
// public's claims, which the previous release reads. The check does not follow what a transaction
// statement commits or rolls back, so each one, also a SAVEPOINT that nothing rolls back to, refuses
// with no finding a record can list. In the control the migration has no transaction statement and
// passes with no record.
func TestATransactionStatementRefusesWithNoFindingARecordCanList(t *testing.T) {
	const (
		temp         = "create temp table claims (token text);\n"
		unrecordable = "controls the transaction in which the migration runner applies the migration, whose commit or rollback the check does not follow, so no record can accept it: "
	)
	for _, tc := range []struct {
		name, sql string
		listed    []string
	}{
		{"a ROLLBACK TO SAVEPOINT", "savepoint s;\n" + temp + "rollback to savepoint s;\ndrop table claims;", []string{"savepoint s;", "rollback to savepoint s;"}},
		{"a ROLLBACK", temp + "rollback;\ndrop table claims;", []string{"rollback;"}},
		{"a COMMIT of an ON COMMIT DROP table", "create temp table claims (token text) on commit drop;\ncommit;\ndrop table claims;", []string{"commit;"}},
		{"a SAVEPOINT that nothing rolls back to", "savepoint s;\n" + temp + "drop table claims;", []string{"savepoint s;"}},
		{"control: no transaction statement", temp + "drop table claims;", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.sql + "\n"
			gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
			var records []acceptedMigration
			if tc.listed != nil {
				var findings []string
				for _, listed := range tc.listed {
					findings = append(findings, "TRANSACTION sha256:"+fileSum(listed))
				}
				records = append(records, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql), previous: []string{commitAt(t, "HEAD~1")},
					findings: findings, reason: "the probe's audit"})
			}
			useRecords(t, records...)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.listed == nil && err != nil {
				t.Errorf("check = %v with output %q, want no refusal", err, out.String())
			}
			for _, listed := range tc.listed {
				if err == nil || !strings.Contains(err.Error(), unrecordable+listed) {
					t.Errorf("check = %v with output %q, want the refusal %q", err, out.String(), unrecordable+listed)
				}
			}
		})
	}
}
