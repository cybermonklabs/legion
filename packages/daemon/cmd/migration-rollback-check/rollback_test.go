//go:build cgo

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestRollbackColumnReads(t *testing.T) {
	t.Parallel()
	sources := map[string]string{
		"store/columns.go": "package store\nconst fields = `select c.suspended_by, c.step_suspended from `\n",
		"store/reads.go": "package store\nconst read = fields + `claims c where c.token = $1`\n" +
			"const other = `select o.old_column from other o where o.kind = 'unused'`\n" +
			"const all = `select r.* from archive.records r`\n" +
			"const save = `insert into inbox (delivery) values ($1) on conflict do update set received = $1`\n" +
			"const update = `update inbox set sequence = $1`\n" +
			"const copy = `copy audit (event) from stdin`\n" +
			"// select unused from claims;\n",
		"store/reads_test.go": "package store\nconst testRead = `select unused from claims`\n",
		"record/v36_reads.go": "package record\n" +
			"const planTaskColumns = `plan_tasks.position, plan_tasks.join_reported, plan_tasks.join_return_to`\n" +
			"const planRead = `select ` + planTaskColumns + ` from plan_tasks where issue = $1`\n" +
			"const phaseRead = `select step_task, step_place from phases where issue = $1`\n" +
			"const attemptRead = `select place, starts from step_starts where issue = $1`\n" +
			"const pullRequestRead = `select forward_read from pull_requests where issue = $1`\n",
	}
	for _, tc := range []struct {
		name string
		sql  string
		want []string
	}{
		{
			name: "historical v35.5.0 suspension drops",
			sql:  "alter table public.claims drop column if exists suspended_by, drop step_suspended;",
			want: []string{"public.claims.suspended_by", "public.claims.step_suspended"},
		},
		{
			name: "historical v36.1.1 to main after retained history and GitHub read row migrations",
			sql: `alter table plan_tasks drop column position, drop column join_reported, drop column join_return_to;
alter table phases drop column step_task, drop column step_place;
alter table step_starts drop column place, drop column starts;
alter table pull_requests drop column if exists forward_read;`,
			want: []string{
				"public.plan_tasks.position", "public.plan_tasks.join_reported", "public.plan_tasks.join_return_to",
				"public.phases.step_task", "public.phases.step_place",
				"public.step_starts.place", "public.step_starts.starts", "public.pull_requests.forward_read",
			},
		},
		{
			name: "renames a column",
			sql:  `alter table "claims" rename column "suspended_by" to end_reason;`,
			want: []string{"public.claims.suspended_by"},
		},
		{
			name: "preserves wildcard reads on the correct schema",
			sql:  `alter table public.records drop column data; alter table archive.records drop column data;`,
			want: []string{"archive.records.data"},
		},
		{
			name: "adds columns and ignores SQL inside comments and data",
			sql: "-- alter table claims drop column suspended_by;\n" +
				"alter table claims add column extra text default 'alter table claims drop column step_suspended';",
		},
		{
			name: "drops columns the old daemon only writes",
			sql:  `alter table inbox drop delivery, drop received, drop sequence; alter table audit drop event;`,
			want: []string{"public.inbox.delivery", "public.inbox.received", "public.inbox.sequence", "public.audit.event"},
		},
		{
			name: "ignores an unread column and an identically named column on another table",
			sql:  `alter table claims drop unused, drop old_column; alter table other drop suspended_by;`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classifyMigration(tc.sql, "")
			if err != nil {
				t.Fatal(err)
			}
			reads, err := previousReads(sources, result.changes)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, change := range result.changes {
				if reads[change.column] != "" {
					got = append(got, change.column.String())
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("rollback errors = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMalformedMigrationIsAnError(t *testing.T) {
	t.Parallel()
	const sql = "alter table claims drop column"
	if _, err := classifyMigration(sql, ""); err == nil || !strings.Contains(err.Error(), "syntax error") || !strings.Contains(err.Error(), sql) {
		t.Fatalf("expected a PostgreSQL syntax error naming %q, got %v", sql, err)
	}
}

func TestMigrationRollbackDDL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sql  string
		want string
	}{
		{"drop table", "drop table claims cascade;", "drops public.claims"},
		{"rename table", "alter table claims rename to old_claims;", `renames public.claims to "old_claims"`},
		{"drop view", "drop view dashboard.open_claims;", "drops dashboard.open_claims"},
		{"rename view", "alter view dashboard.open_claims rename to history;", `renames dashboard.open_claims to "history"`},
		{"change type", "alter table claims alter column session_agent type integer using length(session_agent);", "changes the type of public.claims.session_agent"},
		{"required column", "alter table claims add column country text not null;", "adds a required column public.claims.country without a non-null default"},
		{"null default", "alter table claims add column country text default null::text not null;", "adds a required column public.claims.country without a non-null default"},
		{"volatile default changes retained sequence", "alter table project_pauses add column rollback_probe bigint default pg_catalog.setval('public.project_pauses_id_seq', 1, false); alter table project_pauses drop column rollback_probe;", "cannot classify migration statement: alter table project_pauses add column rollback_probe"},
		{"nullable literal default", "alter table project_pauses add column rollback_probe bigint default null;", ""},
		{"set not null after backfill", "update claims set session_agent = ''; alter table claims alter column session_agent set not null;", "requires a non-null value for public.claims.session_agent"},
		{"check constraint", "alter table claims add constraint enough check (length(session_agent) > 2) not valid;", "adds a CHECK constraint to public.claims"},
		{"check constraint over an existing column", "alter table claims add constraint agent_named check (session_agent <> '');", "adds a CHECK constraint to public.claims"},
		{"unique constraint", "alter table claims add constraint single_agent unique (session_agent);", "adds a UNIQUE constraint to public.claims"},
		{"unique index", "create unique index single_agent on claims (session_agent);", "adds a UNIQUE index to public.claims"},
		{"partial expression index rejects pause resume", "create index rollback_probe on project_pauses ((split_part(reason, ':', 2)::integer)) where ended_at is not null and reason like 'Incident:%';", "index rollback_probe on public.project_pauses has a WHERE predicate"},
		{"expression index", "create index rollback_probe on project_pauses ((split_part(reason, ':', 2)::integer));", "index rollback_probe on public.project_pauses has an expression key"},
		{"partial index with executable predicate", "create index rollback_probe on project_pauses (id) where case when ended_at is not null then split_part(reason, ':', 2)::integer > 0 else false end;", "index rollback_probe on public.project_pauses has a WHERE predicate"},
		{"whole row index expression", "create index rollback_probe on project_pauses ((project_pauses));", "index rollback_probe on public.project_pauses has an expression key"},
		{"check that the added column's default passes", "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);", ""},
		{"check that NULL leaves unknown on an added column without a default", "alter table claims add column attempts bigint check (attempts >= 0);", ""},
		{"check that the added text column's default passes", "alter table claims add column hold text not null default '' constraint claims_hold_check check (hold in ('', 'operator'));", ""},
		{"range check that NULL leaves unknown", "alter table claims add column priority smallint check (priority between 0 and 3);", ""},
		{"check with null test and boolean operators", "alter table claims add column note text check (note is null or note <> ''), add column retries integer default 0 check (not (retries < 0) and retries <= 10);", ""},
		{"check with NOT IN and NOT BETWEEN that the default passes", "alter table claims add column review_state text not null default 'open' check (review_state not in ('closed', 'merged')), add column depth integer not null default 5 check (depth not between 0 and 3);", ""},
		{"check before the default it passes", "alter table claims add column fence bigint check (fence is not null) default 0;", ""},
		{"negated check that NULL leaves unknown", "alter table claims add column attempts bigint check (not (attempts >= 0));", ""},
		{"range check that the default passes", "alter table claims add column priority smallint not null default 2 check (priority between 0 and 3);", ""},
		{"check with OR whose second operand holds", "alter table claims add column note text default 'x' check (note is null or note <> '');", ""},
		{"NOT BETWEEN below the range", "alter table claims add column depth integer not null default -1 check (depth not between 0 and 3);", ""},
		{"smallint default at its upper bound", "alter table claims add column level smallint not null default 32767 check (level > 0);", ""},
		{"check that compares with a NULL literal by <>", "alter table claims add column counter bigint default 0 check (counter <> null);", ""},
		{"IN with a NULL literal that leaves unknown", "alter table claims add column counter bigint default 0 check (counter in (1, null));", ""},
		{"integer literal past integer that the default equals", "alter table claims add column counter bigint not null default 3000000000 check (counter = 3000000000);", ""},
		{"check on a column of type pg_catalog.text after a temporary table named text", "create temp table text (n integer); alter table public.issues add column rollback_probe pg_catalog.text check (rollback_probe is null);", ""},
		{"check that the added column's default fails", "alter table claims add column counter integer default 0 check (counter > 0);", "adds a CHECK constraint to public.claims.counter that is false for its default 0"},
		{"check that the added column's default -1 fails", "alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0);", "adds a CHECK constraint to public.issues.links_seq that is false for its default -1"},
		{"check that AND makes false on NULL", "alter table claims add column attempts bigint check (attempts >= 0 and attempts is not null);", "adds a CHECK constraint to public.claims.attempts that is false for its default NULL"},
		{"text IN that the default misses", "alter table claims add column hold text not null default 'x' check (hold in ('', 'operator'));", "adds a CHECK constraint to public.claims.hold that is false for its default 'x'"},
		{"range check that the default fails", "alter table claims add column priority smallint not null default 5 check (priority between 0 and 3);", "adds a CHECK constraint to public.claims.priority that is false for its default 5"},
		{"check with AND whose second operand fails", "alter table claims add column retries integer default 11 check (not (retries < 0) and retries <= 10);", "adds a CHECK constraint to public.claims.retries that is false for its default 11"},
		{"NOT IN that the default matches", "alter table claims add column review_state text not null default 'closed' check (review_state not in ('closed', 'merged'));", "adds a CHECK constraint to public.claims.review_state that is false for its default 'closed'"},
		{"NOT BETWEEN within the range", "alter table claims add column depth integer not null default 2 check (depth not between 0 and 3);", "adds a CHECK constraint to public.claims.depth that is false for its default 2"},
		{"one of two checks fails", "alter table claims add column fence bigint default 0 check (fence >= 0) check (fence > 0);", "adds a CHECK constraint to public.claims.fence that is false for its default 0"},
		{"check that NULL fails on an added column without a default", "alter table claims add column counter bigint check (counter is not null);", "adds a CHECK constraint to public.claims.counter that is false for its default NULL"},
		{"NOT IN with a NULL literal that the default matches", "alter table claims add column counter bigint default 0 check (counter not in (0, null));", "adds a CHECK constraint to public.claims.counter that is false for its default 0"},
		{"integer literal past integer that the default misses", "alter table claims add column counter bigint not null default 2999999999 check (counter = 3000000000);", "adds a CHECK constraint to public.claims.counter that is false for its default 2999999999"},
		{"hexadecimal number", "alter table claims add column counter bigint default 0 check (counter < 0xdeadbeef);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it has the number 0xdeadbeef, which is not a decimal integer within bigint"},
		{"number with a fraction, which PostgreSQL reads as numeric", "alter table claims add column counter bigint default 0 check (counter > 0.5);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it has the number 0.5, which is not a decimal integer within bigint"},
		{"check that reads a column the previous daemon writes", "alter table claims add column agent_copy text not null default '' check (agent_copy = session_agent);", "adds a CHECK constraint to public.claims.agent_copy that reads public.claims.session_agent"},
		{"check that calls a function", "alter table claims add column agent_note text not null default 'abc' check (length(agent_note) > 2);", "adds a CHECK constraint to public.claims.agent_note whose result for its default the rollback check cannot decide: it calls length"},
		{"check on an added column with a non-literal default", "alter table claims add column counter bigint not null default 0::bigint check (counter >= 0);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: its default is not a literal"},
		{"check that orders text by collation", "alter table claims add column label text not null default 'b' check (label > 'a');", "adds a CHECK constraint to public.claims.label whose result for its default the rollback check cannot decide: it orders text, which depends on the collation"},
		{"check on an added integer column with a fractional default", "alter table claims add column counter integer default 0.6 check (counter > 0);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it has the number 0.6, which is not a decimal integer within bigint"},
		{"smallint default past its upper bound", "alter table claims add column level smallint not null default 32768 check (level > 0);", "adds a CHECK constraint to public.claims.level whose result for its default the rollback check cannot decide: its default 32768 is out of the column's range"},
		{"check that compares with = NULL", "alter table claims add column counter bigint default 0 check (counter = null);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it compares with = NULL, which transform_null_equals can rewrite as IS NULL"},
		{"check that compares NULL = the column", "alter table claims add column counter bigint check (null = counter);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it compares with = NULL, which transform_null_equals can rewrite as IS NULL"},
		{"text literal with a backslash", "alter table claims add column label text not null default 'a\\b' check (label <> E'a\\b');", "adds a CHECK constraint to public.claims.label whose result for its default the rollback check cannot decide: it has a text literal with a backslash, which standard_conforming_strings reads"},
		{"number with an exponent", "alter table claims add column counter bigint check (counter < 1e131072);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it has the number 1e131072"},
		{"check on an added column of a type it does not evaluate", "alter table claims add column inputs jsonb not null default '{}' check (inputs is not null);", "adds a CHECK constraint to public.claims.inputs whose result for its default the rollback check cannot decide: the column's type is not smallint, integer, bigint or text"},
		{"check that compares the added number column with text", "alter table claims add column counter bigint check (counter > 'a');", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it compares a number with a text"},
		{"check after a SET in its migration", "set local search_path = public, pg_catalog; alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);", "adds a CHECK constraint to public.issues.links_seq after the refused statement SET sha256:"},
		{"check on a text column after a SET and a composite type named text", "set local search_path = public, pg_catalog; create type public.text as (a integer, b integer); alter table public.issues add column x text default '(1,)' check (x is not null);", "adds a CHECK constraint to public.issues.x after the refused statement SET sha256:"},
		{"check after a DO block in its migration", "do $$ begin end $$; alter table claims add column fence bigint default 0 check (fence >= 0);", "adds a CHECK constraint to public.claims.fence after the refused statement DO sha256:"},
		{"required column after a SET keeps its own refusal", "set local lock_timeout = '1s'; alter table claims add column release_id bigint not null check (release_id > 0);", "adds a required column public.claims.release_id without a non-null default"},
		{"check on a column of type text after a temporary table named text", "create temp table text (n integer); alter table public.issues add column rollback_probe text check (rollback_probe is null);", "adds a CHECK constraint to public.issues.rollback_probe whose type text names a relation or type the migration creates, which PostgreSQL can find before pg_catalog's"},
		{"check on a column of type int8 after a type pg_temp.int8", "create type pg_temp.int8 as enum ('a'); alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type int8 after a composite type pg_temp.int8", "create type pg_temp.int8 as (a integer); alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type text after a table named text in the session's temporary schema", "create table pg_temp_3.text (n integer); alter table public.issues add column rollback_probe text check (rollback_probe is null);", "adds a CHECK constraint to public.issues.rollback_probe whose type text names a relation or type the migration creates"},
		{"check on a column of type int8 after a type in the session's temporary schema", "create type pg_temp_3.int8 as enum ('a'); alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type text after a temporary table renamed text", "create temp table probe (n integer); alter table probe rename to text; alter table public.issues add column rollback_probe text check (rollback_probe is null);", "adds a CHECK constraint to public.issues.rollback_probe whose type text names a relation or type the migration creates"},
		{"check after a SET on a column of type text after a temporary table named text keeps that refusal", "set local lock_timeout = '1s'; create temp table text (n integer); alter table public.issues add column rollback_probe text check (rollback_probe is null);", "adds a CHECK constraint to public.issues.rollback_probe whose type text names a relation or type the migration creates"},
		{"check after a SET that reads a column the previous daemon writes keeps that refusal", "set local lock_timeout = '1s'; alter table claims add column x bigint check (session_agent <> '');", "adds a CHECK constraint to public.claims.x that reads public.claims.session_agent"},
		{"check that compares two text literals", "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0 and 'a' = 'a');", "adds a CHECK constraint to public.issues.links_seq whose result for its default the rollback check cannot decide: it compares two literals"},
		{"check with a text literal IN a list of text literals", "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0 and 'a' in ('a', 'b'));", "adds a CHECK constraint to public.issues.links_seq whose result for its default the rollback check cannot decide: it compares two literals"},
		{"check whose false part an AND joins with a part it cannot decide", "alter table claims add column counter bigint default -1 check (counter >= 0 and abs(counter) >= 0);", "adds a CHECK constraint to public.claims.counter that is false for its default -1"},
		{"check whose false part an AND joins after a part it cannot decide", "alter table claims add column counter bigint default -1 check (abs(counter) >= 0 and counter >= 0);", "adds a CHECK constraint to public.claims.counter that is false for its default -1"},
		{"BETWEEN whose low bound the default fails and whose high bound it cannot decide", "alter table claims add column counter bigint default -1 check (counter between 0 and abs(5));", "adds a CHECK constraint to public.claims.counter that is false for its default -1"},
		{"NOT of an AND of a false part and a part it cannot decide", "alter table claims add column counter bigint default -1 check (not (counter >= 0 and abs(counter) >= 0));", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it calls abs"},
		{"OR of a false part and a part it cannot decide", "alter table claims add column counter bigint default -1 check (counter >= 0 or abs(counter) >= 0);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it calls abs"},
		{"NOT BETWEEN whose low bound the default fails and whose high bound it cannot decide", "alter table claims add column counter bigint default -1 check (counter not between 0 and abs(5));", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it calls abs"},
		{"NOT IN whose list holds the default and a value it cannot decide, whose type can change the list's operator", "alter table claims add column counter bigint default 0 check (counter not in (0, abs(1)));", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it calls abs"},
		{"NOT IN whose list holds the default and a numeric literal, which can change the list's operator", "alter table claims add column counter bigint default 0 check (counter not in (0, 1.0));", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it has the number 1.0, which is not a decimal integer within bigint"},
		{"IN whose list holds a value other than the default and a value it cannot decide", "alter table claims add column counter bigint default 0 check (counter in (5, abs(1)));", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it calls abs"},
		{"AND of a part it cannot decide and an AND of a false part and a part it cannot decide", "alter table claims add column counter bigint default -1 check (abs(1) > 0 and (abs(counter) >= 0 and counter >= 0));", "adds a CHECK constraint to public.claims.counter that is false for its default -1"},
		{"OR of a false part and an AND of a false part and a part it cannot decide", "alter table claims add column counter bigint default -1 check ((counter >= 0 and abs(counter) >= 0) or counter > 0);", "adds a CHECK constraint to public.claims.counter that is false for its default -1"},
		{"OR of a part it cannot decide and an AND of a false part and a part it cannot decide", "alter table claims add column counter bigint default -1 check ((counter >= 0 and abs(counter) >= 0) or abs(counter) > 0);", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it calls abs"},
		{"NOT of an OR of a true part and a part it cannot decide", "alter table claims add column counter bigint default -1 check (not (counter < 0 or abs(counter) < 0));", "adds a CHECK constraint to public.claims.counter that is false for its default -1"},
		{"NOT of an OR of a false part and a part it cannot decide", "alter table claims add column counter bigint default -1 check (not (counter > 0 or abs(counter) < 0));", "adds a CHECK constraint to public.claims.counter whose result for its default the rollback check cannot decide: it calls abs"},
		{"check that NULL fails on an added column with an explicit DEFAULT NULL", "alter table claims add column counter bigint default null check (counter is not null);", "adds a CHECK constraint to public.claims.counter that is false for its default NULL"},
		{"check on a text column with a COLLATE clause", `alter table claims add column label text collate "C" not null default 'A' check (label <> 'a');`, "adds a CHECK constraint to public.claims.label whose result for its default the rollback check cannot decide: the column has a COLLATE clause"},
		{"check on a column whose type a schema other than pg_catalog qualifies", "alter table claims add column n public.int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose result for its default the rollback check cannot decide: the column's type is not smallint, integer, bigint or text"},
		{"a CHECK the default passes keeps its statement's other refusal", "alter table claims add column fence bigint default 0 check (fence >= 0), enable row level security;", "cannot classify migration statement: alter table claims add column fence"},
		{"a CHECK the default passes keeps a later statement's refusal", "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0); do $$ begin end $$;", "cannot classify migration statement: do $$ begin end $$;"},
		{"default that the same statement sets after a CHECK", "alter table issues add column links_seq bigint default 0 check (links_seq >= 0), alter column links_seq set default -1;", "changes the default of public.issues.links_seq, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table issues add column links_seq"},
		{"default that a later statement sets after a CHECK", "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0); alter table issues alter column links_seq set default -1;", "changes the default of public.issues.links_seq, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table issues alter column links_seq set default -1;"},
		{"default that a later statement drops after a CHECK", "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0); alter table issues alter column links_seq drop default;", "changes the default of public.issues.links_seq, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table issues alter column links_seq drop default;"},
		{"default set after a CHECK on a column the migration renames", "alter table issues add column links_seq bigint default 0 check (links_seq >= 0); alter table issues rename column links_seq to seq; alter table issues alter column seq set default -1;", "changes the default of public.issues.seq, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table issues alter column seq set default -1;"},
		{"default set after a CHECK on a table the migration moves to another schema", "create schema scratch; alter table public.issues add column x bigint default 0 check (x >= 0); alter table public.issues set schema scratch; alter table scratch.issues alter column x set default -1; alter table scratch.issues set schema public;", "changes the default of scratch.issues.x, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table scratch.issues alter column x set default -1;"},
		{"default set with a schema after a CHECK added without one", "alter table issues add column x bigint default 0 check (x >= 0); alter table tenant.issues alter column x set default -1;", "changes the default of tenant.issues.x, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table tenant.issues alter column x set default -1;"},
		{"default set after a CHECK on a table the migration renames", "alter table issues add column x bigint default 0 check (x >= 0); alter table issues rename to issues_old; alter table issues_old alter column x set default -1;", "changes the default of public.issues_old.x, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table issues_old alter column x set default -1;"},
		{"default set after a CHECK on a table whose name a renamed table of another schema had", "alter table public.issues add column x bigint default 0 check (x >= 0); alter table scratch.issues rename to other; alter table public.issues alter column x set default -1;", "changes the default of public.issues.x, and the rollback check read the CHECK that this migration adds to that column against the default it was added with, so no record can accept it: alter table public.issues alter column x set default -1;"},
		{"type changed after a CHECK on the column", "alter table issues add column x text default 'a' check (x <> 'b'); alter table issues alter column x type varchar(1);", "changes the type of public.issues.x, and the rollback check read the CHECK that this migration adds to that column for the type it was added with, so no record can accept it: alter table issues alter column x type varchar(1);"},
		{"check on an added identity column", "alter table issues add column x bigint generated by default as identity (minvalue -1 start with 1) check (x >= 0);", "cannot classify migration statement: alter table issues add column x bigint generated by default as identity"},
		{"check on an added generated column", "alter table issues add column x bigint generated always as (1) stored check (x >= 0);", "cannot classify migration statement: alter table issues add column x bigint generated always as (1) stored"},
		{"identity restarted after a CHECK on the column", "alter table issues add column x bigint default 0 check (x >= 0); alter table issues alter column x restart with -1;", "changes how PostgreSQL fills public.issues.x in a row whose insert leaves it out, and the CHECK that this migration adds to that column was read for how PostgreSQL filled it when it was added, so no record can accept it: alter table issues alter column x restart with -1;"},
		{"identity added after a CHECK on the column", "alter table issues add column x bigint default 0 check (x >= 0); alter table issues alter column x add generated by default as identity;", "changes how PostgreSQL fills public.issues.x in a row whose insert leaves it out, and the CHECK that this migration adds to that column was read for how PostgreSQL filled it when it was added, so no record can accept it: alter table issues alter column x add generated by default as identity;"},
		{"identity dropped after a CHECK on the column", "alter table issues add column x bigint default 0 check (x >= 0); alter table issues alter column x drop identity;", "changes how PostgreSQL fills public.issues.x in a row whose insert leaves it out, and the CHECK that this migration adds to that column was read for how PostgreSQL filled it when it was added, so no record can accept it: alter table issues alter column x drop identity;"},
		{"generated expression set after a CHECK on the column", "alter table issues add column x bigint default 0 check (x >= 0); alter table issues alter column x set expression as (-1);", "changes how PostgreSQL fills public.issues.x in a row whose insert leaves it out, and the CHECK that this migration adds to that column was read for how PostgreSQL filled it when it was added, so no record can accept it: alter table issues alter column x set expression as (-1);"},
		{"generated expression dropped after a CHECK on the column", "alter table issues add column x bigint default 0 check (x >= 0); alter table issues alter column x drop expression;", "changes how PostgreSQL fills public.issues.x in a row whose insert leaves it out, and the CHECK that this migration adds to that column was read for how PostgreSQL filled it when it was added, so no record can accept it: alter table issues alter column x drop expression;"},
		{"check on a column of type int8 after a domain pg_temp.int8", "create domain pg_temp.int8 as bigint; alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates, which PostgreSQL can find before pg_catalog's"},
		{"check on a column of type text after CREATE TABLE AS of a temporary table text", "create temp table text as select 1 as n; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"},
		{"check on a column of type text after SELECT INTO a temporary table text", "select 1 as n into temp table text; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"},
		{"check on a column of type text after EXPLAIN ANALYZE of CREATE TABLE AS", "explain analyze create temp table text as select 1 as n; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"},
		{"check on a column of type text after a materialized view text", "create materialized view text as select 1 as n; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"},
		{"check on a column of type text after a temporary view text", "create temp view text as select 1 as n; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"},
		{"check on a column of type text after a foreign table pg_temp.text", "create foreign table pg_temp.text (n integer) server probe_server; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"},
		{"check on a column of type int8 after a range type pg_temp.int8", "create type pg_temp.int8 as range (subtype = int4); alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type int8 after a range type whose multirange is pg_temp.int8", "create type pg_temp.probe_range as range (subtype = int4, multirange_type_name = pg_temp.int8); alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type int8 after a base type pg_temp.int8", "create type pg_temp.int8 (input = int8in, output = int8out); alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type int8 after a shell type pg_temp.int8", "create type pg_temp.int8; alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type int8 after a type renamed int8", "create type pg_temp.probe as enum ('a'); alter type pg_temp.probe rename to int8; alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type int8 after a domain renamed int8", "alter domain pg_temp.probe rename to int8; alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type text after a foreign table renamed text", "alter foreign table pg_temp.probe rename to text; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"},
		{"check on a column of type int8 after a type moved to pg_temp", "alter type public.int8 set schema pg_temp; alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"check on a column of type text after IMPORT FOREIGN SCHEMA into pg_temp", "import foreign schema remote from server probe_server into pg_temp; alter table public.issues add column p text check (p is null);", "adds a CHECK constraint to public.issues.p whose type text a relation that IMPORT FOREIGN SCHEMA of the migration creates in pg_temp can name, which PostgreSQL can find before pg_catalog's"},
		{"check after a SET on a column of type int8 after a domain pg_temp.int8 keeps that refusal", "set local lock_timeout = '1s'; create domain pg_temp.int8 as bigint; alter table claims add column n int8 default 0 check (n >= 0);", "adds a CHECK constraint to public.claims.n whose type int8 names a relation or type the migration creates"},
		{"required column with a check that NULL leaves unknown", "alter table claims add column release_id bigint not null check (release_id > 0);", "adds a required column public.claims.release_id without a non-null default"},
		{"new table inline foreign key", "create table claim_notes (token text references claims(token));", "adds a FOREIGN KEY referencing public.claims"},
		{"new table foreign key constraint", "create table claim_notes (token text, foreign key (token) references claims(token));", "adds a FOREIGN KEY referencing public.claims"},
		{"new table self reference", "create table claim_notes (id bigint primary key, parent bigint references claim_notes(id));", ""},
		{"procedural SQL", "do $$ begin execute 'drop table claims'; end $$;", "do $$ begin execute 'drop table claims'; end $$;"},
		{"unknown DDL", "alter table claims enable row level security;", "alter table claims enable row level security;"},
		{"update ends existing pauses", "update project_pauses set ended_at = began_at, ended_by_kind = 'operator', ended_by_session = '' where ended_at is null;", "cannot classify migration statement: update project_pauses set ended_at"},
		{"delete existing retained state", "delete from project_pauses where ended_at is null;", "cannot classify migration statement: delete from project_pauses"},
		{"insert can change existing state on conflict", "insert into project_pauses (project) values ('LEGION') on conflict (project) do update set ended_at = null;", "cannot classify migration statement: insert into project_pauses"},
		{"column of a type in another schema, which can be a domain", "alter table issues add column x public.positive_int default 0;", "adds public.issues.x of type public.positive_int, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"column of an information_schema domain", "alter table issues add column x information_schema.cardinal_number default -1;", "adds public.issues.x of type information_schema.cardinal_number, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"column with no default of a type without a schema that PostgreSQL does not define", "alter table issues add column x positive_int;", "adds public.issues.x of type positive_int, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"two columns of such types in one statement", "alter table issues add column x positive_int, add column y retained_progress;", "adds public.issues.x of type positive_int, public.issues.y of type retained_progress, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"a type whose quoted name holds a dot proves no type of a schema", `create type "public.probe" as enum ('ok'); alter table issues add column x public.probe;`, "adds public.issues.x of type public.probe, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"an enum of the migration after a domain of its name in pg_temp", "create type probe as enum ('ok'); create domain pg_temp.probe as integer check (value > 0); alter table issues add column x probe;", "adds public.issues.x of type probe, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"a domain in pg_temp before an enum of the migration of its name", "create domain pg_temp.probe as integer check (value > 0); create type probe as enum ('ok'); alter table issues add column x probe;", "adds public.issues.x of type probe, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"an enum of the migration renamed, and a domain created under its old name", "create type public.probe as enum ('ok'); alter type public.probe rename to renamed_probe; create domain public.probe as integer check (value > 0); alter table issues add column x public.probe;", "adds public.issues.x of type public.probe, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"an enum the migration creates", "create type public.probe_mood as enum ('a'); alter table issues add column x public.probe_mood default 'a';", "adds public.issues.x of type public.probe_mood, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"a composite type the migration creates", "create type probe_pair as (a integer, b integer); alter table issues add column v probe_pair;", "adds public.issues.v of type probe_pair, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"an enum the migration creates, after a column of a type that can be a domain, whose CHECK can rename the enum and create a domain in its place", "create type public.probe as enum ('ok'); alter table claims add column guard public.seed_guard default 0; alter table issues add column x public.probe;", "adds public.issues.x of type public.probe, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"an enum the migration creates, after an index whose operator class can run a function that renames the enum and creates a domain in its place", "create type public.probe as enum ('ok'); create index probe_hash on issues using hash (title public.probe_hash_ops); alter table issues add column x public.probe;", "adds public.issues.x of type public.probe, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"},
		{"control: columns of built-in types and arrays", "alter table issues add column x jsonb default '{}', add column y uuid, add column z text[] default '{}', add column w pg_catalog.varchar(5) default 'abc', add column u positive_int[];", ""},
		{"control: serial columns, which PostgreSQL makes integer columns before it looks up a type", "alter table issues add column s bigserial, add column t serial, add column u smallserial, add column v serial8;", ""},
		{"ALTER TYPE adds an attribute to a composite type a previous release can cast a row to", "alter type retained_progress add attribute note text;", "cannot classify migration statement: alter type retained_progress add attribute note text;"},
		{"ALTER TYPE drops an attribute of a composite type", "alter type retained_progress drop attribute note;", "cannot classify migration statement: alter type retained_progress drop attribute note;"},
		{"ALTER TYPE changes the type of an attribute", "alter type retained_progress alter attribute note type varchar(5);", "cannot classify migration statement: alter type retained_progress alter attribute note type varchar(5);"},
		{"control: a refcursor column", "alter table issues add column r refcursor;", ""},
		{"a CHECK after a column of a type that can be a domain takes that statement's finding", "alter table issues add column x public.positive_int; alter table issues add column links_seq bigint default 0 check (links_seq >= 0);", "adds a CHECK constraint to public.issues.links_seq after the refused statement ALTER TABLE sha256:" + fileSum("alter table issues add column x public.positive_int;") + ", which can change how PostgreSQL reads the CHECK"},
		{"a CHECK after a DO block, in a statement refused for another reason, is named in that statement's refusal", "do $$ begin end $$; alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0), enable row level security;",
			"cannot classify migration statement; the statement also adds a CHECK constraint to public.issues.links_seq after the refused statement DO sha256:" + fileSum("do $$ begin end $$;") +
				", which can change how PostgreSQL reads the CHECK: alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0), enable row level security;\nrecord finding: ALTER TABLE sha256:" +
				fileSum("alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0), enable row level security;")},
		{"control: a CHECK the evaluator reads as false, after a DO block, in a statement refused for another reason keeps its own refusal", "do $$ begin end $$; alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0), enable row level security;",
			"cannot classify migration statement: alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0), enable row level security;"},
		{"control: a CHECK with <= that its default meets", "alter table claims add column n integer default 0 check (n <= 0);", ""},
		{"control: a CHECK with NOT of NOT of an unknown result", "alter table claims add column n integer check (not (not (n > 0)));", ""},
		{"ALTER SEQUENCE after a CHECK on an added identity column, since the sequence can be its identity sequence", "alter table issues add column links_seq bigint generated by default as identity check (links_seq >= 0); alter sequence issues_links_seq_seq restart with -5;", "changes the options of sequence issues_links_seq_seq, which can be the identity sequence of public.issues.links_seq, a column that a new migration adds with a CHECK, so no record can accept it: alter sequence issues_links_seq_seq restart with -5;"},
		{"control: ALTER SEQUENCE in a candidate that adds no CHECK keeps its finding", "alter sequence issues_links_seq_seq restart with 5;", "cannot classify migration statement: alter sequence issues_links_seq_seq restart with 5;\nrecord finding: ALTER SEQ sha256:"},
		{"add-only migration", "alter table outbox add column refusals integer not null default 0; alter table answer_questions add column forward_refusals integer not null default 0;", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classifyMigration(tc.sql, "")
			var diagnostics []string
			if err != nil {
				diagnostics = append(diagnostics, err.Error())
			}
			for _, change := range result.changes {
				diagnostics = append(diagnostics, change.description())
			}
			got := strings.Join(diagnostics, "\n")
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("diagnostics = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPlainIndexesCarryPreviousTableChecksIntoReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sql     string
		method  string
		columns []string
	}{
		{"implicit B-tree", "create index rollback_probe on project_pauses (reason);", "btree", []string{"reason"}},
		{"explicit B-tree on parenthesized column", "create index rollback_probe on project_pauses using btree ((reason));", "btree", []string{"reason"}},
		{"B-tree with included column", "create index rollback_probe on project_pauses ((id)) include (reason);", "btree", []string{"id", "reason"}},
		{"BRIN on pause reason", "create index rollback_probe on project_pauses using brin (reason);", "brin", []string{"reason"}},
		{"GIN with plain key", "create index rollback_probe on project_pauses using gin (reason gin_trgm_ops);", "gin", []string{"reason"}},
		{"GiST with plain key", "create index rollback_probe on project_pauses using gist (reason gist_text_ops);", "gist", []string{"reason"}},
		{"hash index", "create index rollback_probe on project_pauses using hash (reason);", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classifyMigration(tc.sql, "")
			if err != nil {
				t.Fatal(err)
			}
			var want []indexCheck
			if tc.columns != nil {
				want = []indexCheck{{SQL: tc.sql, Table: "project_pauses", Name: "rollback_probe", Method: tc.method, Columns: tc.columns}}
			}
			if !reflect.DeepEqual(result.indexes, want) || len(result.changes) != 0 {
				t.Fatalf("migration = %+v, want only index checks %+v", result, want)
			}
		})
	}
}

func TestIndexesRespectTemporaryTablesCreatedEarlierInTheMigration(t *testing.T) {
	t.Parallel()
	const create = "create temp table project_pauses (reason text) on commit drop;"
	const unqualified = "create index rollback_probe on project_pauses using brin (reason);"
	const qualified = "create index rollback_probe on public.project_pauses using brin (reason);"
	for _, tc := range []struct {
		name string
		sql  string
		want []indexCheck
	}{
		{"unqualified temporary table", create + "\n" + unqualified, []indexCheck{
			{SQL: unqualified, Table: "project_pauses", Name: "rollback_probe", Method: "brin", Columns: []string{"reason"}, EarlierTempTable: true},
		}},
		{"qualified permanent table", create + "\n" + qualified, []indexCheck{
			{SQL: qualified, Schema: "public", Table: "project_pauses", Name: "rollback_probe", Method: "brin", Columns: []string{"reason"}},
		}},
		{"temporary table created afterward", unqualified + "\n" + create, []indexCheck{
			{SQL: unqualified, Table: "project_pauses", Name: "rollback_probe", Method: "brin", Columns: []string{"reason"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classifyMigration(tc.sql, "")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(result.indexes, tc.want) {
				t.Fatalf("catalog checks = %+v, want %+v", result.indexes, tc.want)
			}
		})
	}
}

// TestAStaticCheckRefusesWhatTheReleaseRefuses runs the static check on commits. A column whose
// constant default fails its own CHECK is refused with the refusal that the release's run gives,
// an added column with a constant default passes, and an index on an existing table passes and is
// left to the replay.
func TestAStaticCheckRefusesWhatTheReleaseRefuses(t *testing.T) {
	const migration = daemon + "/internal/store/migrations/20990101000001_probe.up.sql"
	const indexReplay = "needs the replay: migration " + migration + ": B-tree index claims_probe on public.claims " +
		"requires PostgreSQL replay to prove column bounds in the previous release"
	for _, tc := range []struct {
		name, sql, wantErr, wantOut string
	}{
		{"a CHECK its default fails", "alter table claims add column links_seq bigint not null default 0 check (links_seq > 0);\n",
			migration + ": adds a CHECK constraint to public.claims", ""},
		{"a column with a constant default", "alter table claims add column probe_owed boolean not null default false;\n", "", ""},
		{"an index on an existing table", "create index claims_probe on claims (token);\n", "", indexReplay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{migration: tc.sql})
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStatic)
			if tc.wantErr == "" && err != nil {
				t.Errorf("check --static = %v, want a pass", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("check --static = %v, want the refusal %q", err, tc.wantErr)
			}
			if tc.wantOut != "" && !strings.Contains(out.String(), tc.wantOut) {
				t.Errorf("check --static output = %q, want %q", out.String(), tc.wantOut)
			}
			if tc.wantErr == "" {
				return
			}
			release := check(io.Discard, "HEAD~1", "HEAD", runWithReplay)
			if err == nil || release == nil || release.Error() != err.Error() {
				t.Errorf("check --replay = %v, want the static refusal %v", release, err)
			}
		})
	}
}

// runAsChecker makes this test binary run the checker's main() instead of its tests, so a test can
// run the checker as the wrapper does and read its exit status.
const runAsChecker = "LEGION_ROLLBACK_CHECK_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runAsChecker) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestTheCheckerExitsAsTheWrapperReadsIt runs main() as a process on commits. The wrapper reads only
// its exit status and output: a static refusal must exit 1, a static run that leaves an index to the
// replay must exit 0, --replay with --static is a usage error, and a run with neither mode refuses
// the index that a static run leaves to the replay.
func TestTheCheckerExitsAsTheWrapperReadsIt(t *testing.T) {
	const migration = daemon + "/internal/store/migrations/20990101000001_probe.up.sql"
	const index = "create index claims_probe on claims (token);\n"
	checker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		args      []string
		status    int
		want      string
	}{
		{"a static run refuses a CHECK its default fails", "alter table claims add column links_seq bigint not null default 0 check (links_seq > 0);\n",
			[]string{"--static"}, 1, migration + ": adds a CHECK constraint to public.claims"},
		{"a static run leaves an index to the replay", index, []string{"--static"}, 0, "Left to the replay, which must pass: 1 index checks"},
		{"--replay with --static is a usage error", index, []string{"--replay", "--static"}, 2, "usage: migration-rollback-check"},
		{"a run with neither mode refuses the index", index, nil, 1,
			"B-tree index claims_probe on public.claims requires PostgreSQL replay to prove column bounds in the previous release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{migration: tc.sql})
			cmd := exec.Command(checker, append(slices.Clone(tc.args), "HEAD~1", "HEAD")...)
			cmd.Env = append(os.Environ(), runAsChecker+"=1")
			output, err := cmd.CombinedOutput()
			status := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				status = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if status != tc.status || !strings.Contains(string(output), tc.want) {
				t.Errorf("migration-rollback-check %s HEAD~1 HEAD = exit %d, %q; want exit %d with %q",
					strings.Join(tc.args, " "), status, output, tc.status, tc.want)
			}
		})
	}
}

func TestAStaticRunLeavesIndexChecksToTheReplay(t *testing.T) {
	t.Parallel()
	const btreeSQL = "create index rollback_probe on project_pauses (reason);"
	const brinSQL = "create index rollback_brin on project_pauses using brin (reason);"
	indexes := []indexCheck{
		{Migration: "m.up.sql", SQL: btreeSQL, Table: "project_pauses", Name: "rollback_probe", Method: "btree", Columns: []string{"reason"}},
		{Migration: "m.up.sql", SQL: brinSQL, Table: "project_pauses", Name: "rollback_brin", Method: "brin", Columns: []string{"reason"}},
	}
	btree := "migration m.up.sql: B-tree index rollback_probe on public.project_pauses requires PostgreSQL replay to prove column bounds in the previous release: " + btreeSQL
	brin := "migration m.up.sql: BRIN index rollback_brin on public.project_pauses requires PostgreSQL replay to check the previous schema: " + brinSQL
	refused := errors.New("migration n.up.sql: adds a CHECK constraint to public.issues")
	for _, tc := range []struct {
		name     string
		problems []error
		indexes  []indexCheck
		run      runKind
		wantErr  []string
		wantOut  []string
	}{
		{"standalone run refuses the indexes", nil, indexes, runStandalone, []string{btree, brin}, nil},
		{"standalone run refuses both", []error{nil, refused}, indexes, runStandalone, []string{refused.Error(), btree, brin}, nil},
		{"static run passes and lists the indexes", []error{nil}, indexes, runStatic, nil,
			[]string{"Left to the replay, which must pass: 2 index checks", "needs the replay: " + btree, "needs the replay: " + brin}},
		{"static run refuses only its own finding", []error{refused}, indexes, runStatic, []string{refused.Error()},
			[]string{"Left to the replay, which must pass: 2 index checks", "needs the replay: " + btree, "needs the replay: " + brin}},
		{"static run without indexes says nothing", nil, nil, runStatic, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := finishWithoutReplay(&out, tc.problems, tc.indexes, nil, tc.run)
			var gotErr []string
			if err != nil {
				gotErr = strings.Split(err.Error(), "\n")
			}
			if !reflect.DeepEqual(gotErr, tc.wantErr) {
				t.Errorf("refusals = %q, want %q", gotErr, tc.wantErr)
			}
			var gotOut []string
			if text := strings.TrimSuffix(out.String(), "\n"); text != "" {
				gotOut = strings.Split(text, "\n")
			}
			if !reflect.DeepEqual(gotOut, tc.wantOut) {
				t.Errorf("output = %q, want %q", gotOut, tc.wantOut)
			}
		})
	}
}

func TestComparePublishedReplayRuns(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	pass := `{"Package":"` + store + `","Test":"TestOldWrite","Action":"output","Output":"2026/12/31 01:00:44 INFO outbox notice queued row=7 kind=goal-check issue=LEGION-7\n"}` + "\n" +
		`{"Package":"` + store + `","Test":"TestOldWrite","Action":"pass"}` + "\n"
	clone := `{"Package":"` + store + `","Test":"TestOldWrite","Action":"output","Output":"` + cloneMarker + `\n"}` + "\n"
	writeFailure := `{"Package":"` + store + `","Test":"TestOldWrite","Action":"fail"}` + "\n"
	packages := `{"Package":"` + store + `","Action":"pass"}` + "\n" + `{"Package":"` + record + `","Action":"fail"}` + "\n"
	oldFailure := func(message string) string {
		return `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"    record_test.go:7: ` + message + `\n"}` + "\n" +
			`{"Package":"` + record + `","Test":"TestExistingFailure","Action":"fail"}` + "\n"
	}
	recordPass := `{"Package":"` + record + `","Test":"TestOldRead","Action":"pass"}` + "\n"
	recordClone := `{"Package":"` + record + `","Test":"TestOldRead","Action":"output","Output":"` + cloneMarker + `\n"}` + "\n"
	base := pass + recordPass + oldFailure("missing relation at 127.0.0.1:20413 in 14.1ms") + packages
	failure := oldFailure("missing relation at 127.0.0.1:20413 in 14.1ms")
	progress := `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"rollback replay applied candidate migrations: 1\n"}` + "\n"
	good := clone + pass + recordClone + recordPass + progress + failure + packages
	traceSummary := func(count string) string {
		return `{"Package":"` + record + `","Action":"output","Output":"sqlcheck: ` + count +
			` statements sent under a tree scope; 0 of them the daemon's reads of tree state across the project, or not classed\n"}` + "\n"
	}
	historicalFailure := func(column string) string {
		const test = "TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask"
		return `{"Package":"` + store + `","Test":"` + test + `","Action":"output","Output":"    migration_20261225235305_test.go:50: the store reads legion-legion-legion-2-implementer with EndKeptTask false (found false, error ERROR: column ` + column + ` does not exist (SQLSTATE 42703)), want true\n"}` + "\n" +
			`{"Package":"` + store + `","Test":"` + test + `","Action":"fail"}` + "\n"
	}
	failedStorePackages := strings.Replace(packages, `"Action":"pass"`, `"Action":"fail"`, 1)
	historicalBase := pass + recordPass + oldFailure("missing relation at 127.0.0.1:20413 in 14.1ms") + historicalFailure("d.task_launch") + failedStorePackages
	historicalMigrated := clone + pass + recordClone + recordPass + progress + failure
	packageLines := func(kind string, lines ...string) string {
		var events strings.Builder
		for _, line := range lines {
			event, err := json.Marshal(map[string]string{"Package": record, "Action": "output", "Output": line + "\n", "OutputType": kind})
			if err != nil {
				t.Fatal(err)
			}
			events.Write(event)
			events.WriteByte('\n')
		}
		return events.String()
	}
	const noStatement = "sqlcheck: no statement was sent under a tree scope, so this binary's tests checked none"
	flaky := func(action string) string {
		return `{"Package":"` + store + `","Test":"TestFlakyRead","Action":"` + action + `"}` + "\n"
	}
	for _, tc := range []struct {
		name, baseline, migrated, wantError, wantOutput string
	}{
		{"identical failure", base, good, "", "not covered: fails on the untouched v41.11.9 schema"},
		{"identical failure with different trace counts", base + traceSummary("12"), good + traceSummary("16"), "", "not covered: fails on the untouched v41.11.9 schema"},
		{"new failure", base, clone + writeFailure + recordClone + recordPass + failure + packages, store + "/TestOldWrite", ""},
		{"a test that fails on the untouched schema and passes after the migrations", pass + recordPass + failure + flaky("fail") + failedStorePackages, good + flaky("pass"), "", ""},
		{"a test that skips on the untouched schema and passes after the migrations", base + flaky("skip"), good + flaky("pass"), "", ""},
		{"a test that passes on the untouched schema and fails after the migrations", base + flaky("pass"), clone + pass + recordClone + recordPass + progress + failure + flaky("fail") + failedStorePackages,
			"previous daemon test failed after the candidate migrations: " + store + "/TestFlakyRead", ""},
		{"changed failure", base, clone + pass + recordClone + recordPass + oldFailure("missing column") + packages, "failure changed", ""},
		{"a failure whose port and duration change", base, clone + pass + recordClone + recordPass + progress + oldFailure("missing relation at 127.0.0.1:40961 in 43.7ms") + packages, "failure changed", ""},
		{"ordered historical failure", historicalBase, historicalMigrated + historicalFailure("d.task_launch") + failedStorePackages, "", "TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask not covered: fails on the untouched v41.11.9 schema"},
		{"ordered historical failure changed", historicalBase, historicalMigrated + historicalFailure("d.native_task_start_binding") + failedStorePackages, "TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask failure changed", ""},
		{"changed package failure", base, good + `{"Package":"` + record + `","Action":"output","Output":"testdb: drop the cloned database: lost connection\n"}` + "\n", "package failure changed", ""},
		{"missing outcome", base, clone + pass + recordClone + recordPass + packages, "has no migrated result", ""},
		{"no migrated clone", base, pass + recordPass + failure + packages, "no passing test against a candidate-migrated database", ""},
		{"empty baseline", packages, good, "UNKNOWN", ""},
		{"empty migrated run", base, packages, "UNKNOWN", ""},
		{"a package line that only starts like the trace summary", base + packageLines("", "sqlcheck: 12 statements sent under a tree scope; 1 of them refused"), good + packageLines("", "sqlcheck: 12 statements sent under a tree scope; 2 of them refused"), "package failure changed", ""},
		{"a package line that only starts like the summary of no statement", base + packageLines("", "sqlcheck: no statement was sent under a tree scope, yet 3 were"), good + packageLines("", "sqlcheck: no statement was sent under a tree scope, yet 4 were"), "package failure changed", ""},
		{"a package line that differs only in its indent", base + packageLines("", "  testdb: dropped the clone"), good + packageLines("", "testdb: dropped the clone"), "package failure changed", ""},
		{"a package line that only looks like a report", base + packageLines("", "--- note: lost one"), good + packageLines("", "--- note: lost two"), "package failure changed", ""},
		{"a package line whose port and duration differ", base + packageLines("", "testdb: dial 127.0.0.1:5432 in 1.2s"), good + packageLines("", "testdb: dial 127.0.0.1:6543 in 3.4s"), "package failure changed", ""},
		{"a package PASS line without framing", base, good + packageLines("", "PASS"), "package failure changed", ""},
		{
			"a package's own framing, summaries and database names differ only in their numbers",
			base + packageLines("", "testdb: migrated template legion_record_test in 1.2s", "testdb: connected to legion_record_test_0123456789abcdef") +
				packageLines("frame", "FAIL") + traceSummary("12") + packageLines("", noStatement) + packageLines("frame", "FAIL\t"+record+"\t119.873s"),
			good + packageLines("", "testdb: migrated template legion_record_test in 830ms", "rollback replay applied candidate migrations: 2", "testdb: connected to legion_record_test_fedcba9876543210") +
				packageLines("frame", "FAIL") + traceSummary("16") + packageLines("", noStatement) + packageLines("frame", "FAIL\t"+record+"\t69.087s"),
			"", "not covered: fails on the untouched v41.11.9 schema",
		},
		{"the display text of an empty package diagnostic against no package line", base, good + packageLines("", "no direct diagnostic (see any failing subtests)"), "package failure changed", ""},
		{"one blank package line against no package line", base, good + packageLines("", ""), "package failure changed", ""},
		{"a database marker line in the package output that differs", base + packageLines("", "rollback replay database probe_1111111111111111"),
			good + packageLines("", "rollback replay database probe_2222222222222222"), "package failure changed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			old, err := readReplayOutput(io.Discard, strings.NewReader(tc.baseline))
			if err != nil {
				t.Fatal(err)
			}
			new, err := readReplayOutput(io.Discard, strings.NewReader(tc.migrated))
			if err != nil {
				t.Fatal(err)
			}
			old.databases["legion_record_test_0123456789abcdef"], new.databases["legion_record_test_fedcba9876543210"] = true, true
			err = compareReplay(&out, "v41.11.9", old, new)
			const excluded = "TestMigrateAppliesNothingASecondTime not covered: asserts no newer migration exists"
			if !strings.Contains(out.String(), excluded) {
				t.Errorf("output did not explain the exact-catalog exclusion: %q", out.String())
			}
			const equivalent = "TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase not covered: exact catalog-equivalence assertion"
			if !strings.Contains(out.String(), equivalent) || !strings.Contains(out.String(), "private database is upgraded only through the old catalog") {
				t.Errorf("output did not explain the exact schema comparison exclusion: %q", out.String())
			}
			if census := "TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement not covered"; strings.Contains(out.String(), census) {
				t.Errorf("output leaves out the whole census of claim columns: %q", out.String())
			}
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Errorf("result = %v, want %q", err, tc.wantError)
			}
			if !strings.Contains(out.String(), tc.wantOutput) {
				t.Errorf("output = %q, want %q", out.String(), tc.wantOutput)
			}
			checkUncoveredSummary(t, out.String(), "v41.11.9")
		})
	}
}

func goTestEvent(t *testing.T, pkg, name, action, output string) string {
	t.Helper()
	line, err := json.Marshal(map[string]string{"Package": pkg, "Test": name, "Action": action, "Output": output})
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}

// TestAFailureOnBothSchemasDropsOnlyTheRunsOwnNoise compares replay runs whose record package fails
// on both schemas. It wants each case's refusal in full, and wants the output to hold the lines and
// the counts that the case names. Of the lines that leave a test or a package out because it fails
// on the untouched schema, it wants exactly those that the case names; it does not check the two
// lines that leave the catalog tests out, which compareReplay prints once for each comparison. Each
// run holds a store logger record in the store package, the same on both schemas, so most cases
// compare the record package's records; a case that gives the store package records of its own
// compares those too. In outcomes, replies is {C, U} on the untouched schema and then on the
// candidate-migrated schema, and each side of lostDiffer is {C, U, the last number of its range}:
// each case writes these out, so the helpers do not compute them with the check's formula.
func TestAFailureOnBothSchemasDropsOnlyTheRunsOwnNoise(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	const test = "TestOutboxProjectReadsUseTheProjectIndex"
	framed := func(name, report string) string {
		line, err := json.Marshal(map[string]string{"Package": record, "Test": name, "Action": "output", "Output": report + "\n", "OutputType": "frame"})
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n"
	}
	run := func(migrated bool, outputs ...string) string {
		var stream strings.Builder
		for _, pkg := range []string{store, record} {
			if migrated {
				stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "output", cloneMarker+"\n"))
			}
			if pkg == store {
				stream.WriteString(goTestEvent(t, store, "TestOldRead", "output", "2026/12/31 01:00:44 INFO outbox notice queued row=7 kind=goal-check issue=LEGION-7\n"))
			}
			stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "pass", ""))
		}
		for _, output := range outputs {
			stream.WriteString(output)
		}
		stream.WriteString(goTestEvent(t, store, "", "pass", ""))
		stream.WriteString(goTestEvent(t, record, "", "fail", ""))
		return stream.String()
	}
	output := func(name string, lines ...string) string {
		var events strings.Builder
		for _, line := range lines {
			line += "\n"
			for len(line) > 1024 {
				events.WriteString(goTestEvent(t, record, name, "output", line[:1024]))
				line = line[1024:]
			}
			events.WriteString(goTestEvent(t, record, name, "output", line))
		}
		return events.String()
	}
	result := func(name, action string) string {
		return goTestEvent(t, record, name, action, "")
	}
	finished := func(name, action, duration string) string {
		elapsed, err := strconv.ParseFloat(strings.TrimSuffix(duration, "s"), 64)
		if err != nil {
			t.Fatal(err)
		}
		line, err := json.Marshal(map[string]any{"Package": record, "Test": name, "Action": action, "Elapsed": elapsed})
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n"
	}
	const previous = "/work/runner-temp/daemon-rollback-1576877009/previous/packages/daemon/internal/"
	const queuedOutside = "ERROR outbox notice queued outside a commit scope: its line was written at once, before its transaction committed or rolled back callers="
	callers := func(file, line string) string {
		return strconv.Quote("[" + previous + "store/noticelog/noticelog.go:36 " + previous + "record/store_outbox_queue.go:104 " +
			previous + "record/" + file + ":" + line + " " + previous + "record/scaffold_test.go:37]")
	}
	logged := func(at, row string) []string {
		return []string{
			"2026/12/31 " + at + " INFO outbox notice queued row=" + row + " kind=goal-check issue=LEGION-801",
			"2026/12/31 " + at + " " + queuedOutside + callers("goal_checks_test.go", "139"),
		}
	}
	counted := func(untouched, migrated, retriedUntouched, retriedMigrated int) string {
		return fmt.Sprintf("%s store logger records, compared in any order whatever test go test names: %d on the untouched schema, %d on the candidate-migrated schema\n"+
			"%s tree lock retry records, whose number depends on timing, compared by text alone: %d on the untouched schema, %d on the candidate-migrated schema\n",
			record, untouched, migrated, record, retriedUntouched, retriedMigrated)
	}
	retried := func(text string, untouched, migrated int) string {
		return fmt.Sprintf("%s tree lock retry record %s: %d on the untouched schema, %d on the candidate-migrated schema\n", record, text, untouched, migrated)
	}
	const read = "WARN store: a commit's reply was lost; the store says the transaction committed"
	const lost = "WARN store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can"
	const landed = "WARN store: a transaction whose outcome was unknown committed; its commit hooks run now"
	const dropped = "INFO store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped"
	const closed = "ERROR store: the pool closed before the store said whether a transaction committed; its commit hooks did not run"
	outcomes := func(replies [4]int, counts ...[2]int) string {
		messages := []struct {
			name, message string
		}{{"read-committed", read}, {"unread", lost}, {"watched-committed", landed}, {"watched-aborted", dropped}, {"watched-closed", closed}}
		var all [5][2]int
		copy(all[:], counts)
		var lines strings.Builder
		var total [2]int
		for i, message := range messages {
			fmt.Fprintf(&lines, "%s store commit outcome records of kind %s, %s: %d on the untouched schema, %d on the candidate-migrated schema\n",
				record, message.name, message.message, all[i][0], all[i][1])
			total[0] += all[i][0]
			total[1] += all[i][1]
		}
		return fmt.Sprintf("%s store commit outcome records, whose text holds the transaction id and depends on timing: %d on the untouched schema, %d on the candidate-migrated schema\n",
			record, total[0], total[1]) + lines.String() +
			fmt.Sprintf("%s lost commit replies, C proved committed (read-committed and watched-committed) and U unresolved (unread less watched-committed and watched-aborted): C %d and U %d on the untouched schema, C %d and U %d on the candidate-migrated schema\n",
				record, replies[0], replies[1], replies[2], replies[3])
	}
	lostDiffer := func(untouched, migrated [3]int, untouchedLines, migratedLines []string) string {
		message := fmt.Sprintf("%s lost commit replies differ after the candidate migrations: C %d and U %d on the untouched schema allow %d to %d committed, C %d and U %d on the candidate-migrated schema allow %d to %d committed",
			record, untouched[0], untouched[1], untouched[0], untouched[2], migrated[0], migrated[1], migrated[0], migrated[2])
		for _, line := range slices.Sorted(slices.Values(untouchedLines)) {
			message += "\non the untouched schema: " + line
		}
		for _, line := range slices.Sorted(slices.Values(migratedLines)) {
			message += "\non the candidate-migrated schema: " + line
		}
		return message
	}
	inconsistent := func(counts [4]int, lines ...string) string {
		message := fmt.Sprintf("%s lost commit reply records are inconsistent on the untouched schema: %d unread but %d watched-committed, %d watched-aborted and %d watched-closed",
			record, counts[0], counts[1], counts[2], counts[3])
		for _, line := range slices.Sorted(slices.Values(lines)) {
			message += "\non the untouched schema: " + line
		}
		return message
	}
	const lostOld = "2026/12/31 05:46:25 " + lost + ` transaction=6943 hooks=1 error="conn closed" status_error="read the status of transaction 6943: closed pool"`
	const lostNew = "2026/12/31 01:16:30 " + lost + ` transaction=277488 hooks=1 error="conn closed" status_error="read the status of transaction 277488: failed to connect to ` +
		"`user=postgres database=legion_store_test_128b79f6c045a6cf`" + `: 127.34.122.105:60780 (127.34.122.105): failed to receive message"`
	const readOld = "2026/12/31 05:46:25 " + read + ` transaction=6943 error="conn closed"`
	const readOldAgain = "2026/12/31 05:46:26 " + read + ` transaction=6944 error="conn closed"`
	const readNew = "2026/12/31 01:16:30 " + read + ` transaction=277489 error="conn closed"`
	const readNewAgain = "2026/12/31 01:16:31 " + read + ` transaction=277491 error="conn closed"`
	const slowOld = "2026/12/31 05:46:26 " + lost + ` transaction=6944 hooks=1 error="conn closed" status_error="transaction 6944 is still in progress: context deadline exceeded"`
	const slowNew = "2026/12/31 01:16:32 " + lost + ` transaction=277490 hooks=1 error="conn closed" status_error="transaction 277490 is still in progress: context deadline exceeded"`
	const landedOld = "2026/12/31 05:46:28 " + landed + " transaction=6943 hooks=1"
	const closedOld = "2026/12/31 05:46:28 " + closed + " transaction=6943 hooks=1"
	const closedNew = "2026/12/31 01:16:31 " + closed + " transaction=277488 hooks=1"
	recordsDiffer := func(untouched, migrated []string) string {
		message := record + " store logger records differ after the candidate migrations"
		for _, line := range slices.Sorted(slices.Values(untouched)) {
			message += "\non the untouched schema only: " + line
		}
		for _, line := range slices.Sorted(slices.Values(migrated)) {
			message += "\non the candidate-migrated schema only: " + line
		}
		return message
	}
	notCovered := func(name, diagnostic string) string {
		return record + "/" + name + " not covered: fails on the untouched v41.29.0 schema\n" + diagnostic + "\n"
	}
	unplaced := func(schema, line string) string {
		return record + "/" + test + " has a line on the " + schema + " schema that is neither its own output nor a store logger record: " + strconv.Quote(line)
	}
	quietly := func(name, duration string, lines ...string) string {
		return framed(name, "=== RUN   "+name) + output(name, lines...) + framed(name, "--- FAIL: "+name+" ("+duration+")") + finished(name, "fail", duration)
	}
	const header = "    outbox_project_measure_test.go:221: building the shared outbox fixture at 1x"
	const captured = "    outbox_project_measure_test.go:223: captured 17 outbox cases, want 18"
	reported := func(duration, elapsed string, lines ...string) string {
		body := append([]string{header}, lines...)
		return framed(test, "=== RUN   "+test) + framed(test, "=== PAUSE "+test) + framed(test, "=== CONT  "+test) +
			output(test, body...) + framed(test, "--- FAIL: "+test+" ("+duration+")") + finished(test, "fail", elapsed)
	}
	measured := func(duration string, lines ...string) string {
		return reported(duration, duration, lines...)
	}
	failed := "--- FAIL: " + test + " (<duration>)"
	compared := func(lines ...string) string {
		return strings.Join(append(append([]string{header}, lines...), failed), "\n")
	}
	changed := func(name, untouched, migrated string) string {
		return record + "/" + name + " failure changed after the candidate migrations\nuntouched: " + untouched + "\nmigrated: " + migrated
	}
	panicked := func(index string, lines ...string) string {
		return output(test, append([]string{header}, lines...)...) +
			framed(test, "--- FAIL: "+test+" (0.01s)") +
			output(test,
				"panic: runtime error: index out of range ["+index+"] with length "+index+" [recovered]",
				"\tpanic: runtime error: index out of range ["+index+"] with length "+index,
				"",
				"goroutine 41 [running]:",
				"testing.tRunner.func1.2({0x1a2b3c0, 0x1c4d5e0})",
				"\t/usr/local/go/src/testing/testing.go:1734 +0x21c",
			) + finished(test, "fail", "0.01s")
	}
	trace := func(index string) string {
		return strings.Join([]string{
			header,
			"panic: runtime error: index out of range [" + index + "] with length " + index + " [recovered]",
			"\tpanic: runtime error: index out of range [" + index + "] with length " + index,
			"",
			"goroutine 41 [running]:",
			"testing.tRunner.func1.2({0x1a2b3c0, 0x1c4d5e0})",
			"\t/usr/local/go/src/testing/testing.go:1734 +0x21c",
			failed,
		}, "\n")
	}
	payload := func(row string) []string {
		return []string{
			"panic: the outbox fixture broke after this record:",
			"2026/12/31 01:00:44 INFO outbox notice queued row=" + row + " kind=goal-check issue=LEGION-801",
			"",
			"goroutine 41 [running]:",
		}
	}
	crashed := func(row string) string {
		return output(test, header) +
			framed(test, "--- FAIL: "+test+" (0.01s)") + output(test, payload(row)...) + finished(test, "fail", "0.01s")
	}
	crash := func(row string) string {
		return strings.Join(append(append([]string{header}, payload(row)...), failed), "\n")
	}
	timedOut := func(state string) string {
		return output(test, header,
			"panic: test timed out after 10m0s",
			"\trunning tests:",
			"\t\t"+test+" (10m0s)",
			"",
			"goroutine 77 ["+state+"]:",
			"github.com/sjawhar/legion/daemon/internal/record.(*Postgres).HolderClaims(...)",
		) + result(test, "fail")
	}
	timeout := func(state string) string {
		return strings.Join([]string{
			header,
			"panic: test timed out after 10m0s",
			"\trunning tests:",
			"\t\t" + test + " (10m0s)",
			"",
			"goroutine 77 [" + state + "]:",
			"github.com/sjawhar/legion/daemon/internal/record.(*Postgres).HolderClaims(...)",
		}, "\n")
	}
	const parent = "TestEveryProjectReadOfTreeStateRefusesUnderATreeScope"
	lanes := func(order []string, results map[string]string) string {
		var events strings.Builder
		for _, lane := range order {
			name := parent + "/" + lane
			action := results[lane]
			var lines []string
			if action == "fail" {
				lines = append(lines, "    fence_reads_test.go:569: store Store.StartKeptPod sent no statement under Exclusive()")
			}
			events.WriteString(output(name, lines...))
			events.WriteString(framed(name, "    --- "+strings.ToUpper(action)+": "+name+" (2.73s)"))
			events.WriteString(finished(name, action, "2.73s"))
		}
		events.WriteString(output(parent, "    fence_reads_test.go:607: the SQL tracer saw 740 statements under a tree scope"))
		events.WriteString(framed(parent, "--- FAIL: "+parent+" (46.97s)"))
		events.WriteString(finished(parent, "fail", "46.97s"))
		return events.String()
	}
	long := func(missing string) string {
		return "    outbox_project_measure_test.go:223: captured 17 outbox cases, want 18; the cases are " +
			strings.Repeat("record.(*Postgres).HolderClaims statement=1 form=generic ", 20) + "and none of " + missing
	}
	const giveUp, due = "record.(*Postgres).countIntakeGiveUp", "record.(*Postgres).countOutboxDue"
	const tracer = "    fence_reads_test.go:607: the SQL tracer saw 740 statements under a tree scope"
	attribute := func(value string) string {
		line, err := json.Marshal(map[string]string{"Package": record, "Test": test, "Action": "attr", "Key": "observed-schema", "Value": value})
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n" + framed(test, "=== ATTR  "+test+" observed-schema "+value)
	}
	named := func(untouched, migrated string) (string, string) {
		return run(false, measured("18.93s", strings.ReplaceAll(untouched, "<id>", "1111111111111111"))),
			run(true, measured("8.82s", strings.ReplaceAll(migrated, "<id>", "2222222222222222")))
	}
	refusedName := func(line string) string {
		return changed(test, compared(strings.ReplaceAll(line, "<id>", "1111111111111111")), compared(strings.ReplaceAll(line, "<id>", "2222222222222222")))
	}
	acceptedName := func(line string) string {
		return record + "/" + test + " not covered: fails on the untouched v41.29.0 schema\n" + compared(strings.ReplaceAll(line, "<id>", "2222222222222222")) + "\n"
	}
	type comparison struct {
		name, baseline, migrated, wantError, wantOutput, wantCounts string
		oldNames, newNames, notCovered                              []string
	}
	nameCase := func(name, line string, accepted bool) comparison {
		baseline, migrated := named(line, line)
		names := comparison{name: name, baseline: baseline, migrated: migrated, oldNames: []string{"outbox_1111111111111111"}, newNames: []string{"outbox_2222222222222222"}}
		if accepted {
			names.wantOutput = acceptedName(line)
		} else {
			names.wantError = refusedName(line)
		}
		return names
	}
	const needsExclusive = `WARN tree lock: retrying transaction operation=test reason="needs exclusive"`
	const serialization = `WARN tree lock: retrying transaction operation=claims reason=aborted`
	const exclusiveCause = needsExclusive + ` cause="tree lock: the transaction needs the exclusive barrier"`
	const changedCause = `WARN tree lock: retrying transaction operation=test reason="issue changed" cause="the row of TEST-1 changed after this transaction read its copy"`
	const otherChangedCause = `WARN tree lock: retrying transaction operation=test reason="issue changed" cause="the row of TEST-2 changed after this transaction read its copy"`
	const notice1 = "INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801"
	const notice2 = "INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801"
	const unclean = "WARN legion: a session's connection could not be given back clean, so it is closed and not returned to the pool "
	passed := func(name string, lines ...string) string {
		return output(name, lines...) + finished(name, "pass", "0.01s")
	}
	unframed := func(line string) string {
		return goTestEvent(t, record, "", "output", line+"\n")
	}
	previousMessages := []string{
		"2026/12/31 01:00:44 WARN store: a commit's reply was lost; the store says the transaction committed",
		"2026/12/31 01:00:44 WARN store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can tx=1",
		"2026/12/31 01:00:44 WARN store: a transaction whose outcome was unknown committed; its commit hooks run now",
		"2026/12/31 01:00:44 INFO store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped",
		"2026/12/31 01:00:44 ERROR store: the pool closed before the store said whether a transaction committed; its commit hooks did not run",
		"2026/12/31 01:00:44 ERROR store: a commit hook the watcher ran panicked panic=boom",
		"2026/12/31 01:00:44 WARN store: the server sets no idle bound on the project's hold, so a silent holder keeps the hold until TCP ends its session project=legion",
		"2026/12/31 01:00:44 ERROR legion: second pooled connection requested while one is held",
		"2026/12/31 01:00:44 WARN legion: a session's connection could not be given back clean, so it is closed and not returned to the pool",
		"2026/12/31 01:00:44 WARN legion: a write transaction committed with no write statement; open it read-only",
	}
	quietOld := []string{"2026/12/31 01:00:44 " + queuedOutside + callers("goal_checks_test.go", "139"), "2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801"}
	quietNew := []string{"2026/12/31 01:14:17 " + queuedOutside + callers("goal_checks_test.go", "146"),
		"2026/12/31 01:14:17 " + queuedOutside + callers("clear_generation_test.go", "252"), "2026/12/31 01:14:17 INFO outbox notice queued row=3 kind=goal-check issue=LEGION-801"}
	for _, tc := range []comparison{
		{
			name:       "a failure with no store logger record is the same on both schemas",
			baseline:   run(false, measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 0, 0),
		},
		{
			name:     "a database marker line that the test writes on the candidate-migrated schema only",
			baseline: run(false, measured("18.93s", captured)),
			migrated: run(true, measured("8.82s", captured, "rollback replay database probe_1111111111111111")),
			wantError: unplaced("candidate-migrated", "rollback replay database probe_1111111111111111") + "\n" +
				changed(test, compared(captured), compared(captured, "rollback replay database probe_1111111111111111")),
		},
		{
			name:       "equal store logger records written at other times",
			baseline:   run(false, measured("18.93s", append(logged("01:00:44", "2"), captured)...)),
			migrated:   run(true, measured("8.82s", append(logged("01:14:17", "2"), captured)...)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(2, 2, 0, 0),
		},
		{
			name:       "a store logger record whose field changed, written at another time",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+notice1)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+notice2)),
			wantError:  recordsDiffer([]string{"2026/12/31 01:00:44 " + notice1}, []string{"2026/12/31 01:14:17 " + notice2}),
		},
		{
			name:       "a store logger record that go test names for another test on the candidate-migrated schema",
			baseline:   run(false, passed("TestOutboxQueues"), measured("18.93s", captured, "2026/12/31 01:00:44 "+notice2)),
			migrated:   run(true, measured("8.82s", captured), passed("TestOutboxQueues", "2026/12/31 01:14:17 "+notice2)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record that go test names for no test on the untouched schema",
			baseline:   run(false, unframed("2026/12/31 01:00:44 "+notice2), measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+notice2)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record of a passing test that differs",
			notCovered: []string{test},
			baseline:   run(false, passed("TestOutboxQueues", "2026/12/31 01:00:44 "+notice1), measured("18.93s", captured)),
			migrated:   run(true, passed("TestOutboxQueues", "2026/12/31 01:14:17 "+notice2), measured("8.82s", captured)),
			wantError:  recordsDiffer([]string{"2026/12/31 01:00:44 " + notice1}, []string{"2026/12/31 01:14:17 " + notice2}),
		},
		{
			name:       "store logger records in another order",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+notice1, "2026/12/31 01:00:44 "+notice2)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+notice2, "2026/12/31 01:14:17 "+notice1)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(2, 2, 0, 0),
		},
		{
			name:       "an equal store logger record on the other side of the same assertion line",
			baseline:   run(false, measured("18.93s", "2026/12/31 01:00:44 "+notice2, captured)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+notice2)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record twice in place of another",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+notice1, "2026/12/31 01:00:44 "+notice2)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+notice1, "2026/12/31 01:14:18 "+notice1)),
			wantError:  recordsDiffer([]string{"2026/12/31 01:00:44 " + notice2}, []string{"2026/12/31 01:14:18 " + notice1}),
		},
		{
			name:     "a line whose time prefix is not a valid time",
			baseline: run(false, measured("18.93s", captured, "2026/02/30 01:00:44 "+notice2)),
			migrated: run(true, measured("8.82s", captured, "2026/02/31 01:00:44 "+notice2)),
			wantError: unplaced("untouched", "2026/02/30 01:00:44 "+notice2) + "\n" + unplaced("candidate-migrated", "2026/02/31 01:00:44 "+notice2) + "\n" +
				changed(test, compared(captured, "2026/02/30 01:00:44 "+notice2), compared(captured, "2026/02/31 01:00:44 "+notice2)),
		},
		{
			name:       "a store logger record only on the candidate-migrated schema",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+notice2)),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:14:17 " + notice2}),
		},
		{
			name:      "an equal store logger record beside a line that differs",
			baseline:  run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+notice2)),
			migrated:  run(true, measured("8.82s", "    outbox_project_measure_test.go:223: captured 16 outbox cases, want 18", "2026/12/31 01:14:17 "+notice2)),
			wantError: changed(test, compared(captured), compared("    outbox_project_measure_test.go:223: captured 16 outbox cases, want 18")),
		},
		{
			name:       "an equal store logger record before the same panic on both schemas",
			baseline:   run(false, panicked("18", "2026/12/31 01:00:44 "+notice2)),
			migrated:   run(true, panicked("18", "2026/12/31 01:14:17 "+notice2)),
			wantOutput: record + "/" + test + " not covered: fails on the untouched v41.29.0 schema\n",
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record that names the run's own database",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=outbox_1111111111111111 issue=LEGION-801")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 INFO outbox notice queued row=2 kind=outbox_2222222222222222 issue=LEGION-801")),
			oldNames:   []string{"outbox_1111111111111111"},
			newNames:   []string{"outbox_2222222222222222"},
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record that names a database the run did not draw",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=outbox_1111111111111111 issue=LEGION-801")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 INFO outbox notice queued row=2 kind=outbox_2222222222222222 issue=LEGION-801")),
			oldNames:   []string{"outbox_1111111111111111"},
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=outbox_1111111111111111 issue=LEGION-801"},
				[]string{"2026/12/31 01:14:17 INFO outbox notice queued row=2 kind=outbox_2222222222222222 issue=LEGION-801"}),
		},
		{
			name:       "a store logger record whose quoted value names the run's own database",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+unclean+`error="database legion_record_test_1111111111111111 does not exist"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+unclean+`error="database legion_record_test_2222222222222222 does not exist"`)),
			oldNames:   []string{"legion_record_test_1111111111111111"},
			newNames:   []string{"legion_record_test_2222222222222222"},
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record whose quoted value names the run's own database as a quoted identifier",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+unclean+`error="relation \"legion_record_test_1111111111111111\" does not exist"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+unclean+`error="relation \"legion_record_test_2222222222222222\" does not exist"`)),
			oldNames:   []string{"legion_record_test_1111111111111111"},
			newNames:   []string{"legion_record_test_2222222222222222"},
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record whose quoted value names the run's own database beside a line break",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+unclean+`error="database legion_record_test_1111111111111111\nlegion_record_test_1111111111111111 closed"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+unclean+`error="database legion_record_test_2222222222222222\nlegion_record_test_2222222222222222 closed"`)),
			oldNames:   []string{"legion_record_test_1111111111111111"},
			newNames:   []string{"legion_record_test_2222222222222222"},
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record whose quoted value holds the run's own database inside a quoted identifier across a line break",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+unclean+`error="relation \"prefix\nlegion_record_test_1111111111111111 suffix\" does not exist"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+unclean+`error="relation \"prefix\nlegion_record_test_2222222222222222 suffix\" does not exist"`)),
			oldNames:   []string{"legion_record_test_1111111111111111"},
			newNames:   []string{"legion_record_test_2222222222222222"},
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 " + unclean + `error="relation \"prefix\nlegion_record_test_1111111111111111 suffix\" does not exist"`},
				[]string{"2026/12/31 01:14:17 " + unclean + `error="relation \"prefix\nlegion_record_test_2222222222222222 suffix\" does not exist"`}),
		},
		{
			name:       "a store logger record whose quoted value names the run's own database after a quoted identifier across a line break",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+unclean+`error="relation \"prefix\nsuffix\" on database legion_record_test_1111111111111111 is missing"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+unclean+`error="relation \"prefix\nsuffix\" on database legion_record_test_2222222222222222 is missing"`)),
			oldNames:   []string{"legion_record_test_1111111111111111"},
			newNames:   []string{"legion_record_test_2222222222222222"},
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(1, 1, 0, 0),
		},
		{
			name:       "a store logger record whose quoted value names the run's own database and differs after a line break",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+unclean+`error="database legion_record_test_1111111111111111\nclosed"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+unclean+`error="database legion_record_test_2222222222222222\nopen"`)),
			oldNames:   []string{"legion_record_test_1111111111111111"},
			newNames:   []string{"legion_record_test_2222222222222222"},
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 " + unclean + `error="database legion_record_test_1111111111111111\nclosed"`},
				[]string{"2026/12/31 01:14:17 " + unclean + `error="database legion_record_test_2222222222222222\nopen"`}),
		},
		{
			name:       "a store logger record whose quoted value names a database the run did not draw",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+unclean+`error="database legion_record_test_1111111111111111 does not exist"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+unclean+`error="database legion_record_test_2222222222222222 does not exist"`)),
			oldNames:   []string{"legion_record_test_1111111111111111"},
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 " + unclean + `error="database legion_record_test_1111111111111111 does not exist"`},
				[]string{"2026/12/31 01:14:17 " + unclean + `error="database legion_record_test_2222222222222222 does not exist"`}),
		},
		{
			name:       "tree lock retry records whose number differs",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+needsExclusive), passed("TestOutboxQueues")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+needsExclusive), passed("TestOutboxQueues", "2026/12/31 01:14:18 "+needsExclusive, "2026/12/31 01:14:19 "+needsExclusive)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 1, 3) + retried(needsExclusive, 1, 3),
		},
		{
			name:       "a tree lock retry record whose text differs",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+needsExclusive)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+serialization)),
			wantError:  recordsDiffer([]string{"2026/12/31 01:00:44 " + needsExclusive}, []string{"2026/12/31 01:14:17 " + serialization}),
		},
		{
			name:       "a tree lock retry record on one schema only",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+needsExclusive)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+needsExclusive, "2026/12/31 01:14:18 "+serialization)),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:14:18 " + serialization}),
			wantCounts: counted(0, 0, 1, 2) + retried(needsExclusive, 1, 1) + retried(serialization, 0, 1),
		},
		{
			name:       "a record with the tree lock's retry message and other fields",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+needsExclusive)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+needsExclusive, "2026/12/31 01:14:18 WARN tree lock: retrying transaction")),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:14:18 WARN tree lock: retrying transaction"}),
			wantCounts: counted(0, 1, 1, 1) + retried(needsExclusive, 1, 1),
		},
		{
			name:       "tree lock retry records with a cause whose number differs",
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+exclusiveCause), passed("TestOutboxQueues")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+exclusiveCause), passed("TestOutboxQueues", "2026/12/31 01:14:18 "+exclusiveCause, "2026/12/31 01:14:19 "+exclusiveCause)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 1, 3) + retried(exclusiveCause, 1, 3),
		},
		{
			name:       "tree lock retry records whose causes differ",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+changedCause)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+otherChangedCause)),
			wantError:  recordsDiffer([]string{"2026/12/31 01:00:44 " + changedCause}, []string{"2026/12/31 01:14:17 " + otherChangedCause}),
			wantCounts: counted(0, 0, 1, 1) + retried(changedCause, 1, 0) + retried(otherChangedCause, 0, 1),
		},
		{
			name:       "a record with the tree lock's retry message, a cause and another field",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+exclusiveCause)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+exclusiveCause, "2026/12/31 01:14:18 "+exclusiveCause+" attempt=2")),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:14:18 " + exclusiveCause + " attempt=2"}),
			wantCounts: counted(0, 1, 1, 1) + retried(exclusiveCause, 1, 1),
		},
		{
			name:       "records with the tree lock's retry message and another field in place of a cause, whose number differs",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+needsExclusive+" attempt=2")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+needsExclusive+" attempt=2", "2026/12/31 01:14:18 "+needsExclusive+" attempt=2")),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:14:18 " + needsExclusive + " attempt=2"}),
			wantCounts: counted(1, 2, 0, 0),
		},
		{
			name:     "commit outcome records whose transactions, status errors and hooks differ",
			baseline: run(false, measured("18.93s", captured, lostOld, landedOld)),
			migrated: run(true, measured("8.82s", captured, strings.Replace(lostNew, "hooks=1", "hooks=2", 1),
				"2026/12/31 01:16:31 "+landed+" transaction=277488 hooks=2")),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{1, 0, 1, 0}, [2]int{}, [2]int{1, 1}, [2]int{1, 1}),
		},
		{
			name:       "a lost commit reply that committed on one schema and did not commit on the other",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, lostOld, landedOld)),
			migrated:   run(true, measured("8.82s", captured, lostNew, "2026/12/31 01:16:31 "+dropped+" transaction=277488 hooks=1")),
			wantError: lostDiffer([3]int{1, 0, 1}, [3]int{0, 0, 0}, []string{lostOld, landedOld},
				[]string{lostNew, "2026/12/31 01:16:31 " + dropped + " transaction=277488 hooks=1"}),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{1, 0, 0, 0}, [2]int{}, [2]int{1, 1}, [2]int{1, 0}, [2]int{0, 1}),
		},
		{
			name:       "a slow abort on the candidate-migrated schema only",
			baseline:   run(false, measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured, slowNew, "2026/12/31 01:16:33 "+dropped+" transaction=277490 hooks=1")),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{0, 0, 0, 0}, [2]int{}, [2]int{0, 1}, [2]int{}, [2]int{0, 1}),
		},
		{
			name:       "a slow commit on the untouched schema only",
			baseline:   run(false, measured("18.93s", captured, slowOld, "2026/12/31 05:46:27 "+landed+" transaction=6944 hooks=1")),
			migrated:   run(true, measured("8.82s", captured, readNew)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{1, 0, 1, 0}, [2]int{0, 1}, [2]int{1, 0}, [2]int{1, 0}),
		},
		{
			name:       "a pool that closed before the store read the outcome on one schema, against a commit the store read on the other",
			baseline:   run(false, measured("18.93s", captured, lostOld, closedOld)),
			migrated:   run(true, measured("8.82s", captured, readNew)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{0, 1, 1, 0}, [2]int{0, 1}, [2]int{1, 0}, [2]int{}, [2]int{}, [2]int{1, 0}),
		},
		{
			name:       "a commit the store read on one schema, against a pool that closed before the store read the outcome on the other",
			baseline:   run(false, measured("18.93s", captured, readOld)),
			migrated:   run(true, measured("8.82s", captured, lostNew, closedNew)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{1, 0, 0, 1}, [2]int{1, 0}, [2]int{0, 1}, [2]int{}, [2]int{}, [2]int{0, 1}),
		},
		{
			name:       "two commits the store read on one schema, against one reply it could not read on the other",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, readOld, readOldAgain)),
			migrated:   run(true, measured("8.82s", captured, lostNew)),
			wantError:  lostDiffer([3]int{2, 0, 2}, [3]int{0, 1, 1}, []string{readOld, readOldAgain}, []string{lostNew}),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{2, 0, 0, 1}, [2]int{2, 0}, [2]int{0, 1}),
		},
		{
			name:       "one reply the store could not read on one schema, against two commits it read on the other",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, lostOld)),
			migrated:   run(true, measured("8.82s", captured, readNew, readNewAgain)),
			wantError:  lostDiffer([3]int{0, 1, 1}, [3]int{2, 0, 2}, []string{lostOld}, []string{readNew, readNewAgain}),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{0, 1, 2, 0}, [2]int{0, 2}, [2]int{1, 0}),
		},
		{
			name:       "a lost commit reply whose watcher wrote nothing before the test process ended, on one schema only",
			baseline:   run(false, measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured, lostNew)),
			wantOutput: notCovered(test, compared(captured)),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{0, 0, 0, 1}, [2]int{}, [2]int{0, 1}),
		},
		{
			name:       "a lost commit reply that the store read as committed on the candidate-migrated schema only",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured, readNew)),
			wantError:  lostDiffer([3]int{0, 0, 0}, [3]int{1, 0, 1}, nil, []string{readNew}),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{0, 0, 1, 0}, [2]int{0, 1}),
		},
		{
			name:       "a watcher's commit record with no lost commit reply before it",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, landedOld)),
			migrated:   run(true, measured("8.82s", captured, readNew)),
			wantError:  inconsistent([4]int{0, 1, 0, 0}, landedOld),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{1, -1, 1, 0}, [2]int{0, 1}, [2]int{}, [2]int{1, 0}),
		},
		{
			name:       "a watcher's pool close record with no lost commit reply before it",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, closedOld)),
			migrated:   run(true, measured("8.82s", captured)),
			wantError:  inconsistent([4]int{0, 0, 0, 1}, closedOld),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{0, 0, 0, 0}, [2]int{}, [2]int{}, [2]int{}, [2]int{}, [2]int{1, 0}),
		},
		{
			name:       "two pool close records for one lost commit reply",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, lostOld, closedOld, closedOld)),
			migrated:   run(true, measured("8.82s", captured, lostNew)),
			wantError:  inconsistent([4]int{1, 0, 0, 2}, lostOld, closedOld, closedOld),
			wantCounts: counted(0, 0, 0, 0) + outcomes([4]int{0, 1, 0, 1}, [2]int{}, [2]int{1, 1}, [2]int{}, [2]int{}, [2]int{2, 0}),
		},
		{
			name:       "a record with a lost commit reply's message and its fields in another order",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 05:46:25 "+lost+` transaction=6943 error="conn closed" hooks=1 status_error="closed pool"`)),
			migrated:   run(true, measured("8.82s", captured, lostNew)),
			wantError:  recordsDiffer([]string{"2026/12/31 05:46:25 " + lost + ` transaction=6943 error="conn closed" hooks=1 status_error="closed pool"`}, nil),
			wantCounts: counted(1, 0, 0, 0) + outcomes([4]int{0, 0, 0, 1}, [2]int{}, [2]int{0, 1}),
		},
		{
			name:       "a record with a watcher's message and another field",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 05:46:28 "+closed+` transaction=6943 hooks=1 error="closed pool"`)),
			migrated:   run(true, measured("8.82s", captured)),
			wantError:  recordsDiffer([]string{"2026/12/31 05:46:28 " + closed + ` transaction=6943 hooks=1 error="closed pool"`}, nil),
			wantCounts: counted(1, 0, 0, 0) + outcomes([4]int{}),
		},
		{
			name:       "a lost commit reply record whose hooks count is negative, on one schema only",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:16:30 "+lost+" transaction=123 hooks=-1 error=closed status_error=closed")),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:16:30 " + lost + " transaction=123 hooks=-1 error=closed status_error=closed"}),
			wantCounts: counted(0, 1, 0, 0) + outcomes([4]int{}),
		},
		{
			name:       "a lost commit reply record whose transaction is not a number, on one schema only",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:16:30 "+lost+` transaction=tx277488 hooks=1 error="conn closed" status_error="closed pool"`)),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:16:30 " + lost + ` transaction=tx277488 hooks=1 error="conn closed" status_error="closed pool"`}),
			wantCounts: counted(0, 1, 0, 0) + outcomes([4]int{}),
		},
		{
			name:       "lost commit reply records whose transaction is 0 or has a leading zero, on one schema only",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured)),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:16:30 "+lost+` transaction=0 hooks=1 error="conn closed" status_error="closed pool"`,
				"2026/12/31 01:16:31 "+lost+` transaction=0277488 hooks=1 error="conn closed" status_error="closed pool"`)),
			wantError: recordsDiffer(nil, []string{"2026/12/31 01:16:30 " + lost + ` transaction=0 hooks=1 error="conn closed" status_error="closed pool"`,
				"2026/12/31 01:16:31 " + lost + ` transaction=0277488 hooks=1 error="conn closed" status_error="closed pool"`}),
			wantCounts: counted(0, 2, 0, 0) + outcomes([4]int{}),
		},
		{
			name:       "a watcher's commit record whose hooks count has a leading zero, on one schema only",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, lostOld)),
			migrated:   run(true, measured("8.82s", captured, lostNew, "2026/12/31 01:16:31 "+landed+" transaction=277488 hooks=01")),
			wantError:  recordsDiffer(nil, []string{"2026/12/31 01:16:31 " + landed + " transaction=277488 hooks=01"}),
			wantCounts: counted(0, 1, 0, 0) + outcomes([4]int{0, 1, 0, 1}, [2]int{}, [2]int{1, 1}),
		},
		{
			name:       "an equal store logger record in the store package on one schema and in the record package on the other",
			notCovered: []string{test},
			baseline: run(false, goTestEvent(t, store, "TestOutboxQueues", "output", "2026/12/31 01:00:44 "+notice2+"\n"), goTestEvent(t, store, "TestOutboxQueues", "pass", ""),
				passed("TestOutboxQueues"), measured("18.93s", captured)),
			migrated: run(true, goTestEvent(t, store, "TestOutboxQueues", "pass", ""), passed("TestOutboxQueues", "2026/12/31 01:14:17 "+notice2), measured("8.82s", captured)),
			wantError: store + " store logger records differ after the candidate migrations\non the untouched schema only: 2026/12/31 01:00:44 " + notice2 + "\n" +
				recordsDiffer(nil, []string{"2026/12/31 01:14:17 " + notice2}),
			wantCounts: counted(0, 1, 0, 0),
		},
		{
			name:      "a test file's line differs",
			baseline:  run(false, measured("18.93s", captured)),
			migrated:  run(true, measured("8.82s", "    outbox_project_measure_test.go:223: captured 16 outbox cases, want 18")),
			wantError: changed(test, compared(captured), compared("    outbox_project_measure_test.go:223: captured 16 outbox cases, want 18")),
		},
		{
			name:     "a helper's line differs",
			baseline: run(false, measured("18.93s", "    fixture.go:58: seeded 18 outbox cases", captured)),
			migrated: run(true, measured("8.82s", "    fixture.go:58: seeded 17 outbox cases", captured)),
			wantError: changed(test, compared("    fixture.go:58: seeded 18 outbox cases", captured),
				compared("    fixture.go:58: seeded 17 outbox cases", captured)),
		},
		{
			name:     "a line the test writes without a file location differs before the same t.Fatal",
			baseline: run(false, measured("18.93s", "    column exists", captured)),
			migrated: run(true, measured("8.82s", "    column missing", captured)),
			wantError: changed(test, compared("    column exists", captured),
				compared("    column missing", captured)),
		},
		{
			name:     "two relation names that are not the run's database differ",
			baseline: run(false, measured("18.93s", "    outbox_project_measure_test.go:230: relation outbox_2026123100000001 has no project index")),
			migrated: run(true, measured("8.82s", "    outbox_project_measure_test.go:230: relation outbox_2026123100000002 has no project index")),
			wantError: changed(test, compared("    outbox_project_measure_test.go:230: relation outbox_2026123100000001 has no project index"),
				compared("    outbox_project_measure_test.go:230: relation outbox_2026123100000002 has no project index")),
		},
		{
			name:       "each run's own database names differ",
			baseline:   run(false, measured("18.93s", "    connected to legion_record_test_0123456789abcdef", captured)),
			migrated:   run(true, measured("8.82s", "    connected to legion_record_test_fedcba9876543210", captured)),
			oldNames:   []string{"legion_record_test_0123456789abcdef"},
			newNames:   []string{"legion_record_test_fedcba9876543210"},
			wantOutput: record + "/" + test + " not covered: fails on the untouched v41.29.0 schema\n" + compared("    connected to legion_record_test_fedcba9876543210", captured) + "\n",
		},
		{
			name:     "a line that only looks like a report differs in its duration",
			baseline: run(false, measured("18.93s", "    --- FAIL: "+test+"/fixture (1.00s)", captured)),
			migrated: run(true, measured("8.82s", "    --- FAIL: "+test+"/fixture (2.00s)", captured)),
			wantError: changed(test, compared("    --- FAIL: "+test+"/fixture (1.00s)", captured),
				compared("    --- FAIL: "+test+"/fixture (2.00s)", captured)),
		},
		{
			name:      "each run's database name inside a longer identifier",
			baseline:  run(false, measured("18.93s", "    database unavailable: tenant_outbox_1111111111111111")),
			migrated:  run(true, measured("8.82s", "    database unavailable: tenant_outbox_2222222222222222")),
			oldNames:  []string{"outbox_1111111111111111"},
			newNames:  []string{"outbox_2222222222222222"},
			wantError: changed(test, compared("    database unavailable: tenant_outbox_1111111111111111"), compared("    database unavailable: tenant_outbox_2222222222222222")),
		},
		{
			name:      "a literal placeholder against the run's database name",
			baseline:  run(false, measured("18.93s", "    database unavailable: outbox_<database-id>")),
			migrated:  run(true, measured("8.82s", "    database unavailable: outbox_2222222222222222")),
			newNames:  []string{"outbox_2222222222222222"},
			wantError: changed(test, compared("    database unavailable: outbox_<database-id>"), compared("    database unavailable: outbox_2222222222222222")),
		},
		{
			name: "a database marker that is indented in the package output",
			baseline: run(false, goTestEvent(t, record, "", "output", "    rollback replay database legion_record_test_0123456789abcdef\n"),
				measured("18.93s", "    connected to legion_record_test_0123456789abcdef", captured)),
			migrated: run(true, goTestEvent(t, record, "", "output", "    rollback replay database legion_record_test_fedcba9876543210\n"),
				measured("8.82s", "    connected to legion_record_test_fedcba9876543210", captured)),
			wantError: changed(test, compared("    connected to legion_record_test_0123456789abcdef", captured),
				compared("    connected to legion_record_test_fedcba9876543210", captured)) + "\n" +
				record + " package failure changed after the candidate migrations\nuntouched:     rollback replay database legion_record_test_0123456789abcdef" +
				"\nmigrated:     rollback replay database legion_record_test_fedcba9876543210",
		},
		{
			name:      "a clone marker from another source site",
			baseline:  run(false, measured("18.93s", "    fixture_test.go:12: "+replayClone, captured)),
			migrated:  run(true, measured("8.82s", captured)),
			wantError: changed(test, compared("    fixture_test.go:12: "+replayClone, captured), compared(captured)),
		},
		{
			name:     "a template line that the test writes",
			baseline: run(false, measured("18.93s", "testdb: migrated template outbox in old")),
			migrated: run(true, measured("8.82s", "testdb: migrated template outbox in new")),
			wantError: unplaced("untouched", "testdb: migrated template outbox in old") + "\n" + unplaced("candidate-migrated", "testdb: migrated template outbox in new") + "\n" +
				changed(test, compared("testdb: migrated template outbox in old"), compared("testdb: migrated template outbox in new")),
		},
		{
			name:     "a line that differs only by a carriage return",
			baseline: run(false, measured("18.93s", "fixture field\r")),
			migrated: run(true, measured("8.82s", "fixture field")),
			wantError: unplaced("untouched", "fixture field\r") + "\n" + unplaced("candidate-migrated", "fixture field") + "\n" +
				changed(test, compared("fixture field\r"), compared("fixture field")),
		},
		{
			name:      "a line the replay cannot place is the same on both schemas",
			baseline:  run(false, measured("18.93s", captured, "fixture field")),
			migrated:  run(true, measured("8.82s", captured, "fixture field")),
			wantError: unplaced("untouched", "fixture field") + "\n" + unplaced("candidate-migrated", "fixture field"),
		},
		{
			name:      "a blank line outside a panic is the same on both schemas",
			baseline:  run(false, measured("18.93s", captured, "")),
			migrated:  run(true, measured("8.82s", captured, "")),
			wantError: unplaced("untouched", "") + "\n" + unplaced("candidate-migrated", ""),
		},
		{
			name:     "a record in the logger's format whose message is not in the set is the same on both schemas",
			baseline: run(false, measured("18.93s", captured, "2026/12/31 01:00:44 WARN admission: slots reading failed error=timeout")),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:00:44 WARN admission: slots reading failed error=timeout")),
			wantError: unplaced("untouched", "2026/12/31 01:00:44 WARN admission: slots reading failed error=timeout") + "\n" +
				unplaced("candidate-migrated", "2026/12/31 01:00:44 WARN admission: slots reading failed error=timeout"),
		},
		{
			name:     "a record in the logger's format whose message is not in the set differs",
			baseline: run(false, measured("18.93s", captured, "2026/12/31 01:00:44 WARN tree lock: retrying transactions operation=test")),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:14:17 WARN tree lock: retrying transactions operation=test")),
			wantError: unplaced("untouched", "2026/12/31 01:00:44 WARN tree lock: retrying transactions operation=test") + "\n" +
				unplaced("candidate-migrated", "2026/12/31 01:14:17 WARN tree lock: retrying transactions operation=test") + "\n" +
				changed(test, compared(captured, "2026/12/31 01:00:44 WARN tree lock: retrying transactions operation=test"),
					compared(captured, "2026/12/31 01:14:17 WARN tree lock: retrying transactions operation=test")),
		},
		{
			name:     "a store logger message at a level the store does not write it at",
			baseline: run(false, measured("18.93s", captured, "2026/12/31 01:00:44 WARN outbox notice queued row=2 kind=goal-check issue=LEGION-801")),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:00:44 WARN outbox notice queued row=2 kind=goal-check issue=LEGION-801")),
			wantError: unplaced("untouched", "2026/12/31 01:00:44 WARN outbox notice queued row=2 kind=goal-check issue=LEGION-801") + "\n" +
				unplaced("candidate-migrated", "2026/12/31 01:00:44 WARN outbox notice queued row=2 kind=goal-check issue=LEGION-801"),
		},
		{
			name:     "a store logger message that runs on into another word",
			baseline: run(false, measured("18.93s", captured, "2026/12/31 01:00:44 INFO outbox notice queuedrow=2")),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:00:44 INFO outbox notice queuedrow=2")),
			wantError: unplaced("untouched", "2026/12/31 01:00:44 INFO outbox notice queuedrow=2") + "\n" +
				unplaced("candidate-migrated", "2026/12/31 01:00:44 INFO outbox notice queuedrow=2"),
		},
		{
			name:     "a store logger message followed by words that are not fields differs",
			baseline: run(false, measured("18.93s", captured, "2026/12/31 01:00:44 INFO outbox notice queued while checking the owner column")),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:00:44 INFO outbox notice queued while checking the project column")),
			wantError: unplaced("untouched", "2026/12/31 01:00:44 INFO outbox notice queued while checking the owner column") + "\n" +
				unplaced("candidate-migrated", "2026/12/31 01:00:44 INFO outbox notice queued while checking the project column") + "\n" +
				changed(test, compared(captured, "2026/12/31 01:00:44 INFO outbox notice queued while checking the owner column"),
					compared(captured, "2026/12/31 01:00:44 INFO outbox notice queued while checking the project column")),
		},
		{
			name:     "a store logger record with a field whose key is not a bare identifier",
			baseline: run(false, measured("18.93s", captured, "2026/12/31 01:00:44 INFO outbox notice queued row=2 row-id=2")),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:00:44 INFO outbox notice queued row=2 row-id=2")),
			wantError: unplaced("untouched", "2026/12/31 01:00:44 INFO outbox notice queued row=2 row-id=2") + "\n" +
				unplaced("candidate-migrated", "2026/12/31 01:00:44 INFO outbox notice queued row=2 row-id=2"),
		},
		{
			name:      "a time value in a line the test writes differs",
			baseline:  run(false, measured("18.93s", "    pause_test.go:178: the pause ends at 2026-12-31 01:00:44 +0000 UTC", captured)),
			migrated:  run(true, measured("8.82s", "    pause_test.go:178: the pause ends at 2026-12-31 01:14:17 +0000 UTC", captured)),
			wantError: changed(test, compared("    pause_test.go:178: the pause ends at 2026-12-31 01:00:44 +0000 UTC", captured), compared("    pause_test.go:178: the pause ends at 2026-12-31 01:14:17 +0000 UTC", captured)),
		},
		{
			name: "a store logger record that the test prints through t.Logf differs",
			baseline: run(false, measured("18.93s", captured, "    commit_test.go:111: the log:",
				`        time=2026-12-31T01:00:44.120Z level=INFO msg="outbox notice queued" row=1 kind=goal-check issue=LEGION-801`)),
			migrated: run(true, measured("8.82s", captured, "    commit_test.go:111: the log:",
				`        time=2026-12-31T01:00:44.120Z level=INFO msg="outbox notice queued" row=2 kind=goal-check issue=LEGION-801`)),
			wantError: changed(test, compared(captured, "    commit_test.go:111: the log:", `        time=2026-12-31T01:00:44.120Z level=INFO msg="outbox notice queued" row=1 kind=goal-check issue=LEGION-801`),
				compared(captured, "    commit_test.go:111: the log:", `        time=2026-12-31T01:00:44.120Z level=INFO msg="outbox notice queued" row=2 kind=goal-check issue=LEGION-801`)),
		},
		{
			name:     "a store logger record that the test writes through T.Output differs",
			baseline: run(false, measured("18.93s", captured, "    2026/12/31 01:00:44 INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801")),
			migrated: run(true, measured("8.82s", captured, "    2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801")),
			wantError: changed(test, compared(captured, "    2026/12/31 01:00:44 INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801"),
				compared(captured, "    2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801")),
		},
		{
			name:      "a result line whose duration is not its result event's",
			baseline:  run(false, measured("18.93s", captured)),
			migrated:  run(true, reported("8.82s", "9.00s", captured)),
			wantError: changed(test, compared(captured), header+"\n"+captured+"\n--- FAIL: "+test+" (8.82s)"),
		},
		{
			name:       "the same panic on both schemas",
			baseline:   run(false, panicked("18")),
			migrated:   run(true, panicked("18")),
			wantOutput: notCovered(test, trace("18")),
		},
		{
			name:      "a store logger record inside a panic's message differs",
			baseline:  run(false, crashed("1")),
			migrated:  run(true, crashed("2")),
			wantError: changed(test, crash("1"), crash("2")),
		},
		{
			name:       "a store logger record inside a panic's message is the same on both schemas",
			baseline:   run(false, crashed("1")),
			migrated:   run(true, crashed("1")),
			wantOutput: notCovered(test, crash("1")),
		},
		{
			name:     "a later line of a test's message differs",
			baseline: run(false, measured("18.93s", "    outbox_project_measure_test.go:230: the plan of HolderClaims", "        got  Index Scan using outbox_project_idx on outbox")),
			migrated: run(true, measured("8.82s", "    outbox_project_measure_test.go:230: the plan of HolderClaims", "        got  Seq Scan on outbox")),
			wantError: changed(test, compared("    outbox_project_measure_test.go:230: the plan of HolderClaims", "        got  Index Scan using outbox_project_idx on outbox"),
				compared("    outbox_project_measure_test.go:230: the plan of HolderClaims", "        got  Seq Scan on outbox")),
		},
		{
			name:      "a panic differs",
			baseline:  run(false, panicked("18")),
			migrated:  run(true, panicked("17")),
			wantError: changed(test, trace("18"), trace("17")),
		},
		{
			name:      "a timeout's goroutine trace differs",
			baseline:  run(false, timedOut("select")),
			migrated:  run(true, timedOut("chan receive")),
			wantError: changed(test, timeout("select"), timeout("chan receive")),
		},
		{
			name:       "a subtest passes only after the migrations",
			notCovered: []string{parent + "/lane_1"},
			baseline:   run(false, lanes([]string{"lane_1", "lane_2"}, map[string]string{"lane_1": "fail", "lane_2": "fail"})),
			migrated:   run(true, lanes([]string{"lane_1", "lane_2"}, map[string]string{"lane_1": "fail", "lane_2": "pass"})),
			wantError: changed(parent,
				tracer+"\n--- FAIL: "+parent+" (<duration>)\n--- FAIL: "+parent+"/lane_1 (<duration>)\n--- FAIL: "+parent+"/lane_2 (<duration>)",
				tracer+"\n--- FAIL: "+parent+" (<duration>)\n--- FAIL: "+parent+"/lane_1 (<duration>)\n--- PASS: "+parent+"/lane_2 (<duration>)"),
		},
		{
			name:       "parallel subtests finish in another order",
			notCovered: []string{parent + "/lane_1", parent + "/lane_2"},
			baseline:   run(false, lanes([]string{"lane_1", "lane_3", "lane_2"}, map[string]string{"lane_1": "fail", "lane_2": "fail", "lane_3": "pass"})),
			migrated:   run(true, lanes([]string{"lane_2", "lane_1", "lane_3"}, map[string]string{"lane_1": "fail", "lane_2": "fail", "lane_3": "pass"})),
			wantOutput: record + "/" + parent + " not covered: fails on the untouched v41.29.0 schema\n" + tracer + "\n--- FAIL: " + parent + " (<duration>)\n--- FAIL: " + parent + "/lane_1 (<duration>)\n--- FAIL: " + parent + "/lane_2 (<duration>)\n--- PASS: " + parent + "/lane_3 (<duration>)\n",
		},
		{
			name:      "the end of a line longer than 1024 bytes differs",
			baseline:  run(false, measured("18.93s", long(giveUp))),
			migrated:  run(true, measured("8.82s", long(due))),
			wantError: changed(test, compared(long(giveUp)), compared(long(due))),
		},
		{
			name:       "a line longer than 1024 bytes is the same on both schemas",
			baseline:   run(false, measured("18.93s", long(giveUp))),
			migrated:   run(true, measured("8.82s", long(giveUp))),
			wantOutput: record + "/" + test + " not covered: fails on the untouched v41.29.0 schema\n" + compared(long(giveUp)) + "\n",
		},
		nameCase("each run's name after a letter outside ASCII", "    database unavailable: éoutbox_<id>", false),
		nameCase("each run's name after a hyphen", "    database unavailable: tenant-outbox_<id>", false),
		nameCase("each run's name inside a quoted identifier after a hyphen", `    relation "tenant-outbox_<id>" does not exist`, false),
		nameCase("each run's name inside a quoted identifier after a space", `    relation "tenant outbox_<id>" does not exist`, false),
		nameCase("each run's name before a quoted identifier", `    relation outbox_<id>"tenant" does not exist`, false),
		nameCase("each run's name as a whole quoted identifier", `    relation "outbox_<id>" does not exist`, true),
		nameCase("each run's name as the path of a connection string", "    dial postgres:///outbox_<id>?sslmode=disable", true),
		nameCase("each run's name between doubled quotes inside one quoted identifier", `    relation "tenant""outbox_<id>""suffix" does not exist`, false),
		{
			name:       "a store logger record whose callers value is any quoted string",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+queuedOutside+`"not a list"`)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+queuedOutside+`"[/work/a.go:1]"`)),
			wantError:  recordsDiffer([]string{"2026/12/31 01:00:44 " + queuedOutside + `"not a list"`}, []string{"2026/12/31 01:14:17 " + queuedOutside + `"[/work/a.go:1]"`}),
		},
		{
			name:     "store logger records whose fields are not in slog's text form",
			baseline: run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+queuedOutside)),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+queuedOutside+`"[/work/a.go:1 /work/b.go:2`)),
			wantError: unplaced("untouched", "2026/12/31 01:00:44 "+queuedOutside) + "\n" +
				unplaced("candidate-migrated", "2026/12/31 01:14:17 "+queuedOutside+`"[/work/a.go:1 /work/b.go:2`) + "\n" +
				changed(test, compared(captured, "2026/12/31 01:00:44 "+queuedOutside), compared(captured, "2026/12/31 01:14:17 "+queuedOutside+`"[/work/a.go:1 /work/b.go:2`)),
		},
		{
			name:       "a store logger record with another field key",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801 schema=old")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801 schema=new")),
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801 schema=old"},
				[]string{"2026/12/31 01:14:17 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801 schema=new"}),
		},
		{
			name:       "a store logger record whose only change is a field key",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 INFO outbox notice queued row=2 kind=goal-check schema=LEGION-801")),
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801"},
				[]string{"2026/12/31 01:14:17 INFO outbox notice queued row=2 kind=goal-check schema=LEGION-801"}),
		},
		{
			name:       "two store logger records with the same level, other messages and no fields",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 WARN legion: a session's connection could not be given back clean, so it is closed and not returned to the pool")),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 WARN legion: a write transaction committed with no write statement; open it read-only")),
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 WARN legion: a session's connection could not be given back clean, so it is closed and not returned to the pool"},
				[]string{"2026/12/31 01:14:17 WARN legion: a write transaction committed with no write statement; open it read-only"}),
		},
		{
			name:       "store logger records and lost commit replies that both differ",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+notice1, lostOld, landedOld)),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+notice2, lostNew, "2026/12/31 01:16:31 "+dropped+" transaction=277488 hooks=1")),
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 " + notice1}, []string{"2026/12/31 01:14:17 " + notice2}) + "\n" +
				lostDiffer([3]int{1, 0, 1}, [3]int{0, 0, 0}, []string{lostOld, landedOld}, []string{lostNew, "2026/12/31 01:16:31 " + dropped + " transaction=277488 hooks=1"}),
		},
		{
			name:     "a store logger record whose quoted value holds an escape that slog does not write differs",
			baseline: run(false, measured("18.93s", captured, `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \q"`)),
			migrated: run(true, measured("8.82s", captured, `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \z"`)),
			wantError: unplaced("untouched", `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \q"`) + "\n" +
				unplaced("candidate-migrated", `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \z"`) + "\n" +
				changed(test, compared(captured, `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \q"`),
					compared(captured, `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \z"`)),
		},
		{
			name:     "a store logger record whose quoted value holds an escape that slog writes as its character is the same on both schemas",
			baseline: run(false, measured("18.93s", captured, `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \x41"`)),
			migrated: run(true, measured("8.82s", captured, `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \x41"`)),
			wantError: unplaced("untouched", `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \x41"`) + "\n" +
				unplaced("candidate-migrated", `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \x41"`),
		},
		{
			name:       "store logger records whose quoted values hold the escapes slog writes",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, `2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \\q"`)),
			migrated:   run(true, measured("8.82s", captured, `2026/12/31 01:14:17 INFO outbox notice queued row=2 kind="worker \\z \" \t \x00 \u2028 \U000e0001"`)),
			wantError: recordsDiffer([]string{`2026/12/31 01:00:44 INFO outbox notice queued row=2 kind="worker \\q"`},
				[]string{`2026/12/31 01:14:17 INFO outbox notice queued row=2 kind="worker \\z \" \t \x00 \u2028 \U000e0001"`}),
		},
		{
			name:       "each store logger message the previous releases write",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", append([]string{captured}, previousMessages...)...)),
			migrated:   run(true, measured("8.82s", captured)),
			wantError:  recordsDiffer(previousMessages, nil),
		},
		{
			name:       "a test that prints no line of its own, beside store logger records that differ",
			notCovered: []string{"TestAQueueThatOnlyFails"},
			baseline:   run(false, quietly("TestAQueueThatOnlyFails", "0.41s", quietOld...)),
			migrated:   run(true, quietly("TestAQueueThatOnlyFails", "0.37s", quietNew...)),
			wantError:  recordsDiffer(quietOld, quietNew),
		},
		{
			name:       "a test that prints no line of its own, with no store logger record",
			baseline:   run(false, quietly("TestAQueueThatOnlyFails", "0.41s")),
			migrated:   run(true, quietly("TestAQueueThatOnlyFails", "0.37s")),
			wantOutput: notCovered("TestAQueueThatOnlyFails", "--- FAIL: TestAQueueThatOnlyFails (<duration>)"),
		},
		{
			name:      "an attribute that differs",
			baseline:  run(false, attribute("old"), measured("18.93s", captured)),
			migrated:  run(true, attribute("new"), measured("8.82s", captured)),
			wantError: changed(test, "=== ATTR  "+test+" observed-schema old\n"+compared(captured), "=== ATTR  "+test+" observed-schema new\n"+compared(captured)),
		},
		{
			name:      "a framing line of a kind the check does not know differs",
			baseline:  run(false, framed(test, "=== STEP  "+test+" one"), measured("18.93s", captured)),
			migrated:  run(true, framed(test, "=== STEP  "+test+" two"), measured("8.82s", captured)),
			wantError: changed(test, "=== STEP  "+test+" one\n"+compared(captured), "=== STEP  "+test+" two\n"+compared(captured)),
		},
		{
			name:      "a framing line for another test",
			baseline:  run(false, framed(test, "=== CONT  "+test+"/fixture"), measured("18.93s", captured)),
			migrated:  run(true, measured("8.82s", captured)),
			wantError: changed(test, "=== CONT  "+test+"/fixture\n"+compared(captured), compared(captured)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old, err := readReplayOutput(io.Discard, strings.NewReader(tc.baseline))
			if err != nil {
				t.Fatal(err)
			}
			next, err := readReplayOutput(io.Discard, strings.NewReader(tc.migrated))
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.oldNames {
				old.databases[name] = true
			}
			for _, name := range tc.newNames {
				next.databases[name] = true
			}
			var out strings.Builder
			err = compareReplay(&out, "v41.29.0", old, next)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || err.Error() != tc.wantError) {
				t.Errorf("compareReplay = %v\nwant %q", err, tc.wantError)
			}
			if !strings.Contains(out.String(), tc.wantOutput) {
				t.Errorf("output = %q\nwant it to hold %q", out.String(), tc.wantOutput)
			}
			if !strings.Contains(out.String(), tc.wantCounts) {
				t.Errorf("output = %q\nwant it to hold %q", out.String(), tc.wantCounts)
			}
			notCoveredLines := func(text string) []string {
				var lines []string
				for _, line := range strings.Split(text, "\n") {
					if strings.HasSuffix(line, " not covered: fails on the untouched v41.29.0 schema") {
						lines = append(lines, line)
					}
				}
				return slices.Sorted(slices.Values(lines))
			}
			want := notCoveredLines(tc.wantOutput)
			for _, name := range tc.notCovered {
				want = append(want, record+"/"+name+" not covered: fails on the untouched v41.29.0 schema")
			}
			slices.Sort(want)
			if got := notCoveredLines(out.String()); !slices.Equal(got, want) {
				t.Errorf("not-covered lines = %q, want exactly %q", got, want)
			}
			checkUncoveredSummary(t, out.String(), "v41.29.0")
		})
	}
}

// checkUncoveredSummary checks that a replay's output that reaches its pass counts also holds one
// line with the count and names of each test and package output whose own line says that the replay
// does not cover it, because it fails the same way on both schemas; the line counts 0 when there is
// none.
func checkUncoveredSummary(t *testing.T, out, release string) {
	t.Helper()
	if !strings.Contains(out, " tests passed on both schemas and used a candidate-migrated database.") {
		return
	}
	lines := strings.Split(out, "\n")
	var tests, packages []string
	for _, line := range lines {
		name, found := strings.CutSuffix(line, " not covered: fails on the untouched "+release+" schema")
		switch {
		case !found:
		case strings.HasSuffix(name, " package"):
			packages = append(packages, name)
		default:
			tests = append(tests, name)
		}
	}
	names := slices.Sorted(slices.Values(tests))
	for _, pkg := range replayPackages {
		if slices.Contains(packages, pkg+" package") {
			names = append(names, pkg+" package")
		}
	}
	want := fmt.Sprintf("%d previous daemon tests, subtests or package outputs fail the same way on both schemas, so the replay does not cover them", len(names))
	if len(names) == 1 {
		want = "1 previous daemon test, subtest or package output fails the same way on both schemas, so the replay does not cover it"
	}
	if len(names) > 0 {
		want += ": " + strings.Join(names, ", ")
	}
	if n := len(slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return line != want })); n != 1 {
		t.Errorf("output holds %d lines %q, want one:\n%s", n, want, out)
	}
}

// TestTheReplayEndsWithTheCountAndNamesOfWhatItDoesNotCover writes the line that ends the replay's
// comparison, with no name, one and three, off and on GitHub Actions. A parent test and its failing
// subtest count one each, and one name takes the singular. On GitHub Actions a count above 0 also
// becomes a warning annotation, whose text escapes the characters that GitHub reads as its own.
func TestTheReplayEndsWithTheCountAndNamesOfWhatItDoesNotCover(t *testing.T) {
	const many = " previous daemon tests, subtests or package outputs fail the same way on both schemas, so the replay does not cover them"
	const one = "1 previous daemon test, subtest or package output fails the same way on both schemas, so the replay does not cover it"
	const annotation = "::warning title=Daemon rollback replay::"
	for _, tc := range []struct {
		name, actions string
		names, want   []string
	}{
		{"none off GitHub Actions", "", nil, []string{"0" + many}},
		{"none on GitHub Actions", "true", nil, []string{"0" + many}},
		{"one test off GitHub Actions", "", []string{"a/TestOne"}, []string{one + ": a/TestOne"}},
		{"one package on GitHub Actions", "true", []string{"b package"}, []string{one + ": b package", annotation + one + ": b package"}},
		{"a test, its subtest and a package off GitHub Actions", "", []string{"a/TestOne", "a/TestOne/lane_1", "b package"},
			[]string{"3" + many + ": a/TestOne, a/TestOne/lane_1, b package"}},
		{"a test, its subtest and a package on GitHub Actions", "true", []string{"a/TestOne", "a/TestOne/lane_1", "b package"},
			[]string{"3" + many + ": a/TestOne, a/TestOne/lane_1, b package", annotation + "3" + many + ": a/TestOne, a/TestOne/lane_1, b package"}},
		{"a name with a percent sign and a line break on GitHub Actions", "true", []string{"a/TestOne/100%\rrest\nend"},
			[]string{one + ": a/TestOne/100%\rrest", "end", annotation + one + ": a/TestOne/100%25%0Drest%0Aend"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_ACTIONS", tc.actions)
			var out strings.Builder
			reportUncovered(&out, tc.names)
			if got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"); !slices.Equal(got, tc.want) {
				t.Errorf("reportUncovered(%q) with GITHUB_ACTIONS=%q wrote %q, want %q", tc.names, tc.actions, got, tc.want)
			}
		})
	}
}

// TestGapAFailureStillComparesLinesTheRuleDoesNotName runs a failure on both schemas whose output
// differs only in a line that the store's logger does not write in that form: another logger's INFO
// or ERROR record, an outbox notice at another level, or a last line without a newline. Each still refuses.
func TestGapAFailureStillComparesLinesTheRuleDoesNotName(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	const test = "TestOutboxProjectReadsUseTheProjectIndex"
	run := func(migrated bool, outputs ...string) string {
		var stream strings.Builder
		for _, pkg := range []string{store, record} {
			if migrated {
				stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "output", replayCloneLine+"\n"))
			}
			stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "pass", ""))
		}
		stream.WriteString(goTestEvent(t, record, test, "output", "    outbox_project_measure_test.go:223: captured 17 outbox cases, want 18\n"))
		stream.WriteString(goTestEvent(t, record, test, "output", "--- FAIL: "+test+" (1.00s)\n"))
		for _, output := range outputs {
			stream.WriteString(goTestEvent(t, record, test, "output", output))
		}
		stream.WriteString(goTestEvent(t, record, test, "fail", ""))
		stream.WriteString(goTestEvent(t, store, "", "pass", ""))
		stream.WriteString(goTestEvent(t, record, "", "fail", ""))
		return stream.String()
	}
	for _, tc := range []struct{ name, baseline, migrated string }{
		{"another INFO record differs", "2026/12/31 01:00:44 INFO claim released token=a\n", "2026/12/31 01:00:44 INFO claim released token=b\n"},
		{"another ERROR record differs", "2026/12/31 01:00:44 ERROR claim release failed: lock held\n", "2026/12/31 01:00:44 ERROR claim release failed: relation missing\n"},
		{"an outbox notice at another level differs",
			"2026/12/31 01:00:44 WARN outbox notice queued row=2 kind=goal-check issue=LEGION-801\n",
			"2026/12/31 01:00:44 WARN outbox notice queued row=3 kind=goal-check issue=LEGION-801\n"},
		{"a last line without a newline differs", "    column exists", "    column missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old, err := readReplayOutput(io.Discard, strings.NewReader(run(false, tc.baseline)))
			if err != nil {
				t.Fatal(err)
			}
			next, err := readReplayOutput(io.Discard, strings.NewReader(run(true, tc.migrated)))
			if err != nil {
				t.Fatal(err)
			}
			err = compareReplay(io.Discard, "v41.29.0", old, next)
			if want := record + "/" + test + " failure changed after the candidate migrations"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("compareReplay = %v, want it to hold %q", err, want)
			}
		})
	}
}

// TestAReplayThatReadsNoStoreLoggerRecordIsUnknown runs replays whose packages pass on both schemas. When no
// replay package holds a store logger record on either schema, as after a change of the logger's format, the check
// cannot see the records, so it says UNKNOWN and refuses. One record of any kind on either schema is enough.
func TestAReplayThatReadsNoStoreLoggerRecordIsUnknown(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	const unknown = "UNKNOWN: no store logger record was read on either schema in any replay package"
	const notice = "2026/12/31 01:00:44 INFO outbox notice queued row=1 kind=pull-request-missing issue=LEGION-208"
	run := func(migrated bool, lines map[string][]string) string {
		var stream strings.Builder
		for _, pkg := range []string{store, record} {
			if migrated {
				stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "output", replayCloneLine+"\n"))
			}
			for _, line := range lines[pkg] {
				stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "output", line+"\n"))
			}
			stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "pass", ""))
			stream.WriteString(goTestEvent(t, pkg, "", "pass", ""))
		}
		return stream.String()
	}
	for _, tc := range []struct {
		name                string
		untouched, migrated map[string][]string
		wantUnknown         bool
		wantRefusal         string
	}{
		{name: "no record on either schema", wantUnknown: true},
		{
			name:        "lines that the store's logger wrote in another format",
			untouched:   map[string][]string{record: {"2026-12-31T01:00:44Z INFO outbox notice queued row=1 kind=pull-request-missing issue=LEGION-208"}},
			migrated:    map[string][]string{record: {"2026-12-31T01:14:17Z INFO outbox notice queued row=1 kind=pull-request-missing issue=LEGION-208"}},
			wantUnknown: true,
		},
		{name: "an outbox notice on both schemas", untouched: map[string][]string{store: {notice}}, migrated: map[string][]string{store: {notice}}},
		{
			name:      "a tree lock retry record on both schemas",
			untouched: map[string][]string{store: {`2026/12/31 01:00:44 WARN tree lock: retrying transaction operation=test reason="needs exclusive"`}},
			migrated:  map[string][]string{store: {`2026/12/31 01:14:17 WARN tree lock: retrying transaction operation=test reason="needs exclusive"`}},
		},
		{
			name: "a lost commit reply and its pool close on both schemas",
			untouched: map[string][]string{store: {
				`2026/12/31 01:00:44 WARN store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can transaction=6071 hooks=1 error="conn closed" status_error="read the status of transaction 6071: closed pool"`,
				"2026/12/31 01:00:45 ERROR store: the pool closed before the store said whether a transaction committed; its commit hooks did not run transaction=6071 hooks=1",
			}},
			migrated: map[string][]string{store: {
				`2026/12/31 01:14:17 WARN store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can transaction=277473 hooks=1 error="conn closed" status_error="read the status of transaction 277473: closed pool"`,
				"2026/12/31 01:14:18 ERROR store: the pool closed before the store said whether a transaction committed; its commit hooks did not run transaction=277473 hooks=1",
			}},
		},
		{
			name:        "an outbox notice on the untouched schema only",
			untouched:   map[string][]string{store: {notice}},
			wantRefusal: store + " store logger records differ after the candidate migrations\non the untouched schema only: " + notice,
		},
		{
			name:        "an outbox notice on the candidate-migrated schema only",
			migrated:    map[string][]string{store: {notice}},
			wantRefusal: store + " store logger records differ after the candidate migrations\non the candidate-migrated schema only: " + notice,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old, err := readReplayOutput(io.Discard, strings.NewReader(run(false, tc.untouched)))
			if err != nil {
				t.Fatal(err)
			}
			next, err := readReplayOutput(io.Discard, strings.NewReader(run(true, tc.migrated)))
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			err = compareReplay(&out, "v41.29.0", old, next)
			if got := strings.Count(out.String(), unknown+"\n"); tc.wantUnknown && got != 1 || !tc.wantUnknown && strings.Contains(out.String(), unknown) {
				t.Errorf("output = %q, want %q %d times", out.String(), unknown, map[bool]int{true: 1}[tc.wantUnknown])
			}
			switch {
			case tc.wantUnknown && (err == nil || !strings.Contains(err.Error(), unknown)):
				t.Errorf("compareReplay = %v, want it to hold %q", err, unknown)
			case !tc.wantUnknown && err != nil && strings.Contains(err.Error(), unknown):
				t.Errorf("compareReplay = %v, want no %q", err, unknown)
			case !tc.wantUnknown && tc.wantRefusal == "" && err != nil:
				t.Errorf("compareReplay = %v, want no refusal", err)
			case !tc.wantUnknown && tc.wantRefusal != "" && (err == nil || err.Error() != tc.wantRefusal):
				t.Errorf("compareReplay = %v, want %q", err, tc.wantRefusal)
			}
		})
	}
}

func TestReplayExcludesOnlyTheTwoOldCatalogAssertions(t *testing.T) {
	t.Parallel()
	pattern := regexp.MustCompile(replayTestSkip)
	for name, want := range map[string]bool{
		"TestMigrateAppliesNothingASecondTime":                           true,
		"TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase":       true,
		"TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement": false,
		"TestMigrateAppliesNothingASecondTimeAfterRollback":              false,
		"TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabaseReads":  false,
		"TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask":    false,
	} {
		if got := pattern.MatchString(name); got != want {
			t.Errorf("excluded %s = %t, want %t", name, got, want)
		}
	}
}

func TestReplayKeepsHistoricalClaimAssertionsInAnOrderedFixture(t *testing.T) {
	t.Parallel()
	const original = `func TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask(t *testing.T) {
	for token, want := range map[string]bool{
		"legion-legion-legion-2-implementer": true,
		"legion-legion-legion-2-planner":     false,
		"legion-legion-legion-2-tester":      false,
	} {
		c, found, err := st.ReadClaim(ctx, claim.Token(token))
		if err != nil || !found || c.EndKeptTask != want {
			t.Fatal(err, want)
		}
	}
}`
	const expected = `func TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask(t *testing.T) {
	for _, fixture := range []struct {
		token string
		want bool
	}{
		{"legion-legion-legion-2-implementer", true},
		{"legion-legion-legion-2-planner", false},
		{"legion-legion-legion-2-tester", false},
	} {
		token, want := fixture.token, fixture.want
		c, found, err := st.ReadClaim(ctx, claim.Token(token))
		if err != nil || !found || c.EndKeptTask != want {
			t.Fatal(err, want)
		}
	}
}`
	if got := orderHistoricalClaimFixtures(original); got != expected {
		t.Errorf("ordered fixture = %s\nwant %s", got, expected)
	}
	unrelated := strings.Replace(original, "TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask", "TestAnotherHistoricalFixture", 1)
	if got := orderHistoricalClaimFixtures(unrelated); got != unrelated {
		t.Error("the overlay changed a different historical test")
	}
}

// TestReplayRecordsEachDatabaseNameTheTestProcessDrawsThroughItsHook overlays the previous release's
// testdb.RandomName: each name it draws goes to rollbackReplayDatabase, which the overlay adds, and
// not to the test output, which a test can also write.
func TestReplayRecordsEachDatabaseNameTheTestProcessDrawsThroughItsHook(t *testing.T) {
	t.Parallel()
	const original = `func RandomName(prefix string) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(suffix[:]), nil
}`
	const expected = `func RandomName(prefix string) (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	name := prefix + "_" + hex.EncodeToString(suffix[:])
	if err := rollbackReplayDatabase(name); err != nil {
		return "", err
	}
	return name, nil
}`
	if got, err := injectReplayDatabases(original); err != nil || got != expected {
		t.Errorf("injected RandomName = %s, %v\nwant %s", got, err, expected)
	}
	changed := strings.Replace(original, "hex.EncodeToString", "base32.StdEncoding.EncodeToString", 1)
	if _, err := injectReplayDatabases(changed); err == nil {
		t.Error("the overlay accepted a RandomName that it does not recognize")
	}
}

// TestTheReplayKnowsACloneOnlyByTheSiteItsOverlayWrites prepares the overlay of a previous tree and
// reads the line of the t.Log call in the file that the overlay adds to testdb. A test that logs the
// clone marker from that site used a candidate-migrated clone; the same text from another site, or
// without its indent, does not count. The overlay also adds the database hook, whose source
// TestTheDatabaseHookAppendsEachNameToTheReplaysFileAndNeedsIt builds and runs.
func TestTheReplayKnowsACloneOnlyByTheSiteItsOverlayWrites(t *testing.T) {
	t.Parallel()
	base, previous := t.TempDir(), t.TempDir()
	dir := filepath.Join(previous, daemon, "internal/testpg/testdb")
	writeTree(t, filepath.Join(previous, daemon), replayOverlayFixture(t))
	overlay, err := prepareReplayOverlay(base, previous)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	var files struct{ Replace map[string]string }
	if err := json.Unmarshal(contents, &files); err != nil {
		t.Fatal(err)
	}
	injected, err := os.ReadFile(files.Replace[filepath.Join(dir, "template.go")])
	if err != nil || !strings.Contains(string(injected), "\t\trollbackReplayClone(t)\n") {
		t.Errorf("injected template = %s, %v; want a call of rollbackReplayClone(t)", injected, err)
	}
	if databases, err := os.ReadFile(files.Replace[filepath.Join(dir, replayDatabaseHook)]); err != nil || string(databases) != replayDatabaseSource {
		t.Errorf("database hook = %s, %v; want the source of replayDatabaseSource", databases, err)
	}
	hook := files.Replace[filepath.Join(dir, "rollback_replay.go")]
	if hook == "" {
		t.Fatalf("the overlay adds no file with the clone marker: %v", files.Replace)
	}
	source, err := os.ReadFile(hook)
	if err != nil {
		t.Fatal(err)
	}
	before, _, found := strings.Cut(string(source), "t.Log(")
	if !found {
		t.Fatalf("the clone hook has no t.Log call: %s", source)
	}
	site := fmt.Sprintf("    rollback_replay.go:%d: %s", strings.Count(before, "\n")+1, replayClone)
	if site != cloneMarker {
		t.Errorf("clone marker = %q, want the fixtures' %q", site, cloneMarker)
	}
	for line, want := range map[string]bool{site: true, "    fixture_test.go:12: " + replayClone: false, strings.TrimSpace(site): false} {
		output, err := json.Marshal(line + "\n")
		if err != nil {
			t.Fatal(err)
		}
		stream := `{"Package":"p","Test":"TestOldRead","Action":"output","Output":` + string(output) + "}\n" +
			`{"Package":"p","Test":"TestOldRead","Action":"pass"}` + "\n"
		suite, err := readReplayOutput(io.Discard, strings.NewReader(stream))
		if err != nil {
			t.Fatal(err)
		}
		if got := suite.cases["p/TestOldRead"].clone; got != want {
			t.Errorf("clone after %q = %v, want %v", line, got, want)
		}
	}
}

// TestAnOutputEventWithAStoreLoggerRecordAndNoPackageIsUnknown reads a store logger record from an
// output event that names no package. The comparison keys each record by its event's package, so such a
// record would join no replayed package and never be compared: the read must say UNKNOWN. The same
// record with its package, and a line that is not a record in an event with no package, read cleanly.
func TestAnOutputEventWithAStoreLoggerRecordAndNoPackageIsUnknown(t *testing.T) {
	t.Parallel()
	const record = "2026/12/31 01:00:44 INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801"
	unknown := fmt.Sprintf("UNKNOWN: an output event with a store logger record has no Package: %q", record)
	for _, tc := range []struct {
		name, pkg, test, line, wantError string
	}{
		{"a record in a test's output with no package", "", "TestOldRead", record, unknown},
		{"a record outside a test with no package", "", "", record, unknown},
		{"a record in a test's output with its package", "p", "TestOldRead", record, ""},
		{"a record outside a test with its package", "p", "", record, ""},
		{"a line that is not a record with no package", "", "TestOldRead", "    fixture_test.go:12: read", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			output, err := json.Marshal(tc.line + "\n")
			if err != nil {
				t.Fatal(err)
			}
			stream := `{"Package":"` + tc.pkg + `","Test":"` + tc.test + `","Action":"output","Output":` + string(output) + "}\n" +
				`{"Package":"` + tc.pkg + `","Test":"` + tc.test + `","Action":"pass"}` + "\n"
			_, err = readReplayOutput(io.Discard, strings.NewReader(stream))
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || err.Error() != tc.wantError) {
				t.Errorf("readReplayOutput = %v, want %q", err, tc.wantError)
			}
		})
	}
}

// TestTheDatabaseHookAppendsEachNameToTheReplaysFileAndNeedsIt builds the hook that the overlay adds to
// the previous release's testdb, beside a main that calls it, and runs it. Each call appends its name and
// a newline to the file that LEGION_ROLLBACK_DATABASES names. With the variable unset, or naming no file,
// it returns an error, so testdb.RandomName draws no name that the replay cannot read.
func TestTheDatabaseHookAppendsEachNameToTheReplaysFileAndNeedsIt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, source := range map[string]string{
		"go.mod":                       "module rollbackreplay\n\ngo 1.22\n",
		"testdb/" + replayDatabaseHook: replayDatabaseSource,
		"testdb/draw.go":               "package testdb\n\nfunc Draw(name string) error { return rollbackReplayDatabase(name) }\n",
		"main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"rollbackreplay/testdb\"\n)\n\n" +
			"func main() {\n\tfor _, name := range os.Args[1:] {\n\t\tif err := testdb.Draw(name); err != nil {\n\t\t\tfmt.Println(err)\n\t\t\tos.Exit(1)\n\t\t}\n\t}\n}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var environment []string
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, replayDatabases+"=") {
			environment = append(environment, variable)
		}
	}
	hook := filepath.Join(dir, "hook")
	build := exec.Command("go", "build", "-o", hook, ".")
	build.Dir, build.Env = dir, append(slices.Clone(environment), "CGO_ENABLED=0", "GOWORK=off")
	if _, err := testgo.Output(build); err != nil {
		t.Fatalf("build the database hook: %v", err)
	}
	draw := func(variables []string, names ...string) (string, error) {
		cmd := exec.Command(hook, names...)
		cmd.Env = append(slices.Clone(environment), variables...)
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	file := filepath.Join(dir, "names")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := draw([]string{replayDatabases + "=" + file}, "outbox_0123456789abcdef", "legion_store_test_template_fedcba9876543210"); err != nil {
		t.Fatalf("the hook with its file = %v: %s", err, output)
	}
	if output, err := draw([]string{replayDatabases + "=" + file}, "legion_record_test_0011223344556677"); err != nil {
		t.Fatalf("the hook with its file, again = %v: %s", err, output)
	}
	if names, err := os.ReadFile(file); err != nil || string(names) != "outbox_0123456789abcdef\nlegion_store_test_template_fedcba9876543210\nlegion_record_test_0011223344556677\n" {
		t.Errorf("the hook's file holds %q, %v; want each name and its newline, in order", names, err)
	}
	for what, variables := range map[string][]string{
		"unset":          nil,
		"empty":          {replayDatabases + "="},
		"naming no file": {replayDatabases + "=" + filepath.Join(dir, "missing")},
	} {
		if output, err := draw(variables, "outbox_0123456789abcdef"); err == nil {
			t.Errorf("the hook with %s %s = nil (%q), want an error", replayDatabases, what, output)
		}
	}
	if names, err := os.ReadFile(file); err != nil || strings.Count(string(names), "\n") != 3 {
		t.Errorf("the hook's file holds %q, %v after the refused calls; want the three names alone", names, err)
	}
}

// TestTheComparisonPrintsTheNamesAndTemplatesOfEachRunAndDoesNotJudgeThem reads the stream of each
// schema run with testdb's "migrated template <prefix>" lines, and the names file through
// readReplayDatabases. The comparison prints the count of names and of templates on every run. It does
// not judge them: runReplayPackage judges each package's names file after that package's test process
// exits (TestEachPackageProcessJudgesItsOwnNamesFile), so each file gives one UNKNOWN for each prefix
// that falls short, under its own package's label. runReplayTests merges the packages' names, and the
// comparison adds no UNKNOWN for them, even for an empty file.
// testdb prints its migrated-template line while a test runs, so the store package's stream gives
// it to a test, and the record package's stream holds it outside any test.
func TestTheComparisonPrintsTheNamesAndTemplatesOfEachRunAndDoesNotJudgeThem(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	run := func(migrated, templates bool) string {
		var stream strings.Builder
		for _, pkg := range []string{store, record} {
			if templates {
				test := map[string]string{store: "TestOldRead"}[pkg]
				stream.WriteString(goTestEvent(t, pkg, test, "output", "testdb: migrated template legion_"+pkg[strings.LastIndexByte(pkg, '/')+1:]+"_test in 1.2s\n"))
			}
			if migrated {
				stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "output", replayCloneLine+"\n"))
			}
			if pkg == store {
				stream.WriteString(goTestEvent(t, store, "TestOldRead", "output", "2026/12/31 01:00:44 INFO outbox notice queued row=7 kind=goal-check issue=LEGION-7\n"))
			}
			stream.WriteString(goTestEvent(t, pkg, "TestOldRead", "pass", ""))
			stream.WriteString(goTestEvent(t, pkg, "", "pass", ""))
		}
		return stream.String()
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name                string
		templates           bool
		untouched, migrated string
	}{
		{name: "an empty file", templates: true, untouched: "", migrated: "legion_store_test_template_0000000000000000\n" +
			"legion_record_test_template_0000000000000000\nlegion_store_test_0000000000000000\nlegion_store_test_0000000000000001\n" +
			"legion_store_test_0000000000000002\nlegion_store_test_0000000000000003\nlegion_store_test_0000000000000004\n"},
		{name: "no migrated template and no name", untouched: "", migrated: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			suites := map[string]replaySuite{}
			for schema, contents := range map[string]string{"untouched": tc.untouched, "candidate-migrated": tc.migrated} {
				suite, err := readReplayOutput(io.Discard, strings.NewReader(run(schema == "candidate-migrated", tc.templates)))
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-")+"-"+schema)
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := readReplayDatabases(path, suite.databases); err != nil {
					t.Fatal(err)
				}
				suites[schema] = suite
			}
			var out strings.Builder
			err := compareReplay(&out, "v41.29.0", suites["untouched"], suites["candidate-migrated"])
			if err != nil {
				t.Errorf("compareReplay = %v, want nil", err)
			}
			templates := map[bool]int{true: 2}[tc.templates]
			for schema, contents := range map[string]string{"untouched": tc.untouched, "candidate-migrated": tc.migrated} {
				want := fmt.Sprintf("The database hook wrote %d names for %d migrated templates on the %s schema\n", strings.Count(contents, "\n"), templates, schema)
				if !strings.Contains(out.String(), want) {
					t.Errorf("output = %q\nwant it to hold %q", out.String(), want)
				}
			}
		})
	}
}

// TestEachPackageProcessJudgesItsOwnNamesFile runs runReplayTests over a stand-in test binary for
// each replayed package, on each schema. Each binary prints testdb's migrated-template line for its
// package, unless the case has no template, and appends to its own names file the template names and
// clone names that the case gives it. testdb draws <prefix>_template_<16 hex> through RandomName before
// it prints that line, so a file with fewer such names than lines lost names on the way: the run says
// UNKNOWN for that package's file, once, with that package's label, however many other names the file
// holds, template names with the other package's prefix among them, and whatever the other package's
// file holds. With every file full and every line a drawn name, the run reads every name cleanly.
// When each binary's file ends with a line that testdb.RandomName does not draw, the run returns
// that parse error, also when the file holds its template's name. When the file holds only clone
// names before that line, the run returns the parse error and no UNKNOWN: runReplayPackage judges a
// names file only when it reads the whole file cleanly, so it does not judge the missing template
// names.
func TestEachPackageProcessJudgesItsOwnNamesFile(t *testing.T) {
	t.Parallel()
	unknown := func(drawn int, pkg, schema string) string {
		return fmt.Sprintf("run replay tests in github.com/sjawhar/legion/daemon/internal/%s: UNKNOWN: the database hook wrote %d legion_%s_test_template_ names for 1 migrated legion_%s_test templates on the %s schema", pkg, drawn, pkg, pkg, schema)
	}
	type drawn struct{ templates, clones int }
	for _, tc := range []struct {
		name              string
		migrated          bool
		noTemplate        bool
		store, record     drawn
		otherPrefixByFile map[string][]string
		malformed         string
		wantUnknown       []string
		wantError         string
	}{
		{name: "both packages' files are empty",
			wantUnknown: []string{unknown(0, "store", "untouched"), unknown(0, "record", "untouched")}},
		{name: "one package's file is empty, the other's is full", store: drawn{1, 50},
			wantUnknown: []string{unknown(0, "record", "untouched")}},
		{name: "one package's file holds clone names and not its template's name", store: drawn{1, 50}, record: drawn{0, 500},
			wantUnknown: []string{unknown(0, "record", "untouched")}},
		{name: "one package's file is empty on the candidate-migrated schema", migrated: true, store: drawn{1, 0},
			wantUnknown: []string{unknown(0, "record", "candidate-migrated")}},
		{name: "both packages' files are full", store: drawn{1, 50}, record: drawn{1, 50}},
		{name: "both packages' files are full on the candidate-migrated schema", migrated: true, store: drawn{1, 50}, record: drawn{1, 50}},
		{name: "files with more template names than templates", store: drawn{2, 0}, record: drawn{3, 2}},
		{name: "no migrated template and no name", noTemplate: true},
		{name: "each package's file holds a template name with the other package's prefix", store: drawn{1, 0},
			otherPrefixByFile: map[string][]string{"store": {"legion_record_test_template_0000000000000000"}, "record": {"legion_store_test_template_0000000000000001"}},
			wantUnknown:       []string{unknown(0, "record", "untouched")}},
		{name: "both packages' files are full and end with a line that is not a drawn name", store: drawn{1, 50}, record: drawn{1, 50},
			malformed: "rollback replay database outbox_0123456789abcdef",
			wantError: `hold "rollback replay database outbox_0123456789abcdef", which testdb.RandomName does not draw`},
		{name: "each package's file holds clone names and no template name, and ends with a line that is not a drawn name", store: drawn{0, 50}, record: drawn{0, 50},
			malformed: "rollback replay database outbox_0123456789abcdef",
			wantError: `hold "rollback replay database outbox_0123456789abcdef", which testdb.RandomName does not draw`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree, build, migrations := t.TempDir(), t.TempDir(), ""
			if tc.migrated {
				migrations = t.TempDir()
			}
			for _, pkg := range replayPackages {
				short := filepath.Base(pkg)
				if err := os.MkdirAll(filepath.Join(tree, strings.TrimPrefix(pkg, replayModule)), 0o700); err != nil {
					t.Fatal(err)
				}
				names := map[string]drawn{"store": tc.store, "record": tc.record}[short]
				var file []string
				for i := range names.templates {
					file = append(file, fmt.Sprintf("legion_%s_test_template_%016x", short, i))
				}
				for i := range names.clones {
					file = append(file, fmt.Sprintf("legion_%s_test_%016x", short, i+1))
				}
				file = append(file, tc.otherPrefixByFile[short]...)
				if tc.malformed != "" {
					file = append(file, tc.malformed)
				}
				script := "#!/bin/sh\n"
				if len(file) > 0 {
					script += "printf '%s\\n' '" + strings.Join(file, "' '") + `' >> "$` + replayDatabases + `"` + "\n"
				}
				if !tc.noTemplate {
					script += "echo 'testdb: migrated template legion_" + short + "_test in 1.2s'\n"
				}
				script += "echo '=== RUN   TestOldRead'\necho '--- PASS: TestOldRead (0.00s)'\necho PASS\n"
				if err := testexec.WriteFile(filepath.Join(build, short+".test"), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			suite, err := runReplayTests(io.Discard, tree, build, "", migrations, 0, nil)
			switch {
			case tc.wantError != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || strings.Contains(err.Error(), "UNKNOWN: the database hook") {
					t.Errorf("runReplayTests = %v, want it to hold %q and no UNKNOWN about the hook", err, tc.wantError)
				}
			case len(tc.wantUnknown) > 0:
				var lines []string
				if err != nil {
					lines = strings.Split(err.Error(), "\n")
				}
				if want := slices.Sorted(slices.Values(tc.wantUnknown)); !slices.Equal(slices.Sorted(slices.Values(lines)), want) {
					t.Errorf("runReplayTests = %v, want exactly %q, each once", err, want)
				}
			case err != nil:
				t.Errorf("runReplayTests = %v, want nil", err)
			}
			if want := tc.store.templates + tc.store.clones + tc.record.templates + tc.record.clones + len(tc.otherPrefixByFile["store"]) + len(tc.otherPrefixByFile["record"]); len(suite.databases) != want {
				t.Errorf("runReplayTests read %d names, want %d", len(suite.databases), want)
			}
		})
	}
}

// replayStandIn is the source of a test binary that stands in for each previous daemon package. Its
// TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement reads the integer columns of the
// schema it runs on and runs one subtest named <table>.<column> for each, as 49.0.0's test reads them
// from information_schema. It fails the subtest of a column it has no write for, as that test fails on
// a column that a newer migration adds, and the subtest of a column whose write the schema refuses.
// Each file it reads holds names for the untouched schema or for the candidate-migrated one, which
// LEGION_ROLLBACK_MIGRATIONS tells apart. The two old catalog assertions fail if they run.
var replayStandIn = `package standin

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func names(t *testing.T, file string) []string {
	schema := "untouched"
	if os.Getenv("LEGION_ROLLBACK_MIGRATIONS") != "" {
		schema = "candidate-migrated"
	}
	contents, err := os.ReadFile(file + "." + schema)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(contents))
}

func TestOldRead(t *testing.T) {
	fmt.Fprintln(os.Stderr, "2026/12/31 01:00:44 INFO outbox notice queued row=7 kind=goal-check issue=LEGION-7")
	if os.Getenv("LEGION_ROLLBACK_MIGRATIONS") != "" {
		fmt.Println(` + strconv.Quote(replayCloneLine) + `)
	}
}

func TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement(t *testing.T) {
	refused := map[string]bool{}
	for _, column := range names(t, "refused") {
		refused[column] = true
	}
	for _, column := range names(t, "columns") {
		t.Run(column, func(t *testing.T) {
			switch {
			case column != "claims.deaths":
				t.Fatalf("%s is an integer column of a claim write with no write in this test", column)
			case refused[column]:
				t.Fatalf("the schema refused the write of %s", column)
			}
		})
	}
}

func TestMigrateAppliesNothingASecondTime(t *testing.T) {
	t.Fatal("the replay ran an old catalog assertion")
}

func TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase(t *testing.T) {
	t.Fatal("the replay ran an old catalog assertion")
}
`

// TestAnOldSubtestNamedForAColumnTheCandidateAddsDoesNotRun runs replaySchemas over the replayStandIn
// test binary. On the candidate-migrated schema the replay leaves out each subtest that names, as
// <table>.<column>, a column that the candidate migrations add, when no subtest of that name ran on the
// untouched schema: the previous daemon cannot know that column, and its subtest has nothing to be
// compared with. The replay says so in its output. It still refuses a failure on a column both schemas
// have, a subtest with no untouched result that names no column the candidate adds, and a failure on a
// column that the candidate adds but the untouched schema already has. It runs no old catalog assertion.
// A new failure in the store package also fails the package on the candidate-migrated schema alone, and
// the comparison refuses that too. In each case, untouched and migrated are the store package's integer
// columns on each schema, and refused names each column whose write the candidate-migrated schema
// refuses.
func TestAnOldSubtestNamedForAColumnTheCandidateAddsDoesNotRun(t *testing.T) {
	t.Parallel()
	module := t.TempDir()
	for name, source := range map[string]string{"go.mod": "module standin\n\ngo 1.22\n", "doc.go": "package standin\n", "standin_test.go": replayStandIn} {
		if err := os.WriteFile(filepath.Join(module, name), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	standIn := filepath.Join(t.TempDir(), "standin.test")
	build := exec.Command("go", "test", "-c", "-o", standIn, ".")
	build.Dir, build.Env = module, append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
	if _, err := testgo.Output(build); err != nil {
		t.Fatalf("build the stand-in test binary: %v", err)
	}
	binary, err := os.ReadFile(standIn)
	if err != nil {
		t.Fatal(err)
	}
	const test = replayModule + "internal/store/TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement"
	failed := func(name string) string { return "previous daemon test failed after the candidate migrations: " + name }
	const packageChanged = replayModule + "internal/store package failure changed after the candidate migrations"
	unknown := func(subtest string) string { return "UNKNOWN: " + test + "/" + subtest + " has no untouched result" }
	for _, tc := range []struct {
		name                         string
		untouched, migrated, refused string
		added                        []string
		wantRefusals                 []string
		wantNotRun                   []string
	}{
		{name: "subtests named for integer columns among five columns the candidate adds",
			untouched: "claims.deaths", migrated: "claims.deaths claims.architect_exit_streak claims.uncertain_budget",
			added:      []string{"claims.tree_left", "claims.architect_exit_streak", "claims.operator_tree", "claims.uncertain_budget", "claims.architect_exit_step"},
			wantNotRun: []string{"claims.architect_exit_step", "claims.architect_exit_streak", "claims.operator_tree", "claims.tree_left", "claims.uncertain_budget"}},
		{name: "a failure on a column both schemas have",
			untouched: "claims.deaths", migrated: "claims.deaths claims.architect_exit_streak", refused: "claims.deaths", added: []string{"claims.architect_exit_streak"},
			wantRefusals: []string{failed(test), failed(test + "/claims.deaths"), packageChanged}, wantNotRun: []string{"claims.architect_exit_streak"}},
		{name: "a subtest with no untouched result that names no column the candidate adds",
			untouched: "claims.deaths", migrated: "claims.deaths claims.other", added: []string{"claims.architect_exit_streak"},
			wantRefusals: []string{failed(test), "UNKNOWN: " + test + "/claims.other has no untouched result", packageChanged}, wantNotRun: []string{"claims.architect_exit_streak"}},
		{name: "a failure on a column the candidate adds that the untouched schema already has",
			untouched: "claims.deaths", migrated: "claims.deaths", refused: "claims.deaths", added: []string{"claims.deaths"},
			wantRefusals: []string{failed(test), failed(test + "/claims.deaths"), packageChanged}},
		{name: "no column the candidate adds", untouched: "claims.deaths", migrated: "claims.deaths"},
		{name: "subtests whose names extend or resemble a column the candidate adds",
			untouched: "claims.deaths", migrated: "claims.deaths claims.architect_exit_streak claims.architect_exit_streak_max old_claims.architect_exit_streak claims_architect_exit_streak",
			added: []string{"claims.architect_exit_streak", "claims.architect_exit_step"},
			wantRefusals: []string{failed(test), unknown("claims.architect_exit_streak_max"), unknown("old_claims.architect_exit_streak"),
				unknown("claims_architect_exit_streak"), packageChanged},
			wantNotRun: []string{"claims.architect_exit_step", "claims.architect_exit_streak"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree, buildDir := t.TempDir(), t.TempDir()
			for _, pkg := range replayPackages {
				dir := filepath.Join(tree, strings.TrimPrefix(pkg, replayModule))
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				files := map[string]string{"columns.untouched": "", "columns.candidate-migrated": "", "refused.untouched": "", "refused.candidate-migrated": ""}
				if filepath.Base(pkg) == "store" {
					files["columns.untouched"], files["columns.candidate-migrated"], files["refused.candidate-migrated"] = tc.untouched, tc.migrated, tc.refused
				}
				for name, contents := range files {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := testexec.WriteFile(filepath.Join(buildDir, filepath.Base(pkg)+".test"), binary, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var out strings.Builder
			err := replaySchemas(&out, "v49.0.0", tree, buildDir, "", filepath.Join(tree, "migrations"), 2, tc.added, nil)
			var refusals []string
			if err != nil {
				for line := range strings.SplitSeq(err.Error(), "\n") {
					if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "--- ") &&
						!strings.HasPrefix(line, "untouched: ") && !strings.HasPrefix(line, "migrated: ") {
						refusals = append(refusals, line)
					}
				}
			}
			if !slices.Equal(slices.Sorted(slices.Values(refusals)), slices.Sorted(slices.Values(tc.wantRefusals))) {
				t.Errorf("replaySchemas refused %q, want %q\nerror: %v", refusals, tc.wantRefusals, err)
			}
			for _, column := range tc.wantNotRun {
				want := "Left out on the candidate-migrated schema: any subtest named " + column + " one level below a test; the candidate migrations add that column, and no subtest of that name ran on the untouched v49.0.0 schema\n"
				if !strings.Contains(out.String(), want) {
					t.Errorf("output does not say %q:\n%s", want, out.String())
				}
			}
			if got := strings.Count(out.String(), "Left out on the candidate-migrated schema: "); got != len(tc.wantNotRun) {
				t.Errorf("output names %d left-out subtests, want %d:\n%s", got, len(tc.wantNotRun), out.String())
			}
			if strings.Contains(out.String(), "the replay ran an old catalog assertion") {
				t.Errorf("the replay ran an old catalog assertion:\n%s", out.String())
			}
		})
	}
}

// TestAddedColumnsNamesEachTableColumnANewMigrationAdds reads the columns that a migration adds, as
// the names that an old test gives its subtests: <table>.<column>, whatever schema the statement names.
func TestAddedColumnsNamesEachTableColumnANewMigrationAdds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"#19287's migration, two columns in one statement",
			"alter table claims\n  add column architect_exit_streak integer not null default 0,\n  add column architect_exit_step text not null default '';\n",
			[]string{"claims.architect_exit_streak", "claims.architect_exit_step"}},
		{"two statements", "alter table claims add column operator_tree boolean;\nalter table claims add column tree_left boolean;\n",
			[]string{"claims.operator_tree", "claims.tree_left"}},
		{"a schema-qualified table and IF NOT EXISTS", "alter table if exists public.claims add column if not exists tree_left boolean;",
			[]string{"claims.tree_left"}},
		{"a new table's columns and not its constraints", "create table if not exists public.goal_notes (id bigint primary key, body text not null, unique (id, body));",
			[]string{"goal_notes.id", "goal_notes.body"}},
		{"an attribute of a composite type", "alter type claim_state add attribute reason text;", nil},
		{"statements that add no column",
			"alter table claims drop column deaths;\nalter table claims rename column step to stage;\nalter table claims alter column deaths set default 0;\ncreate index claims_deaths on claims (deaths);\n",
			nil},
		{"SQL the parser refuses", "alter table claims add column (;", nil},
	} {
		if got := addedColumns(tc.sql); !slices.Equal(got, tc.want) {
			t.Errorf("%s: addedColumns = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestTheReplayReadsOnlyTheDatabaseNamesTheHookWrites reads the file that rollbackReplayDatabase
// appends to. Each line must be one name that testdb.RandomName draws; any other content, a last
// line without its newline, or a missing file stops the replay.
func TestTheReplayReadsOnlyTheDatabaseNamesTheHookWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tc := range []struct {
		name, contents string
		want           []string
		wantError      bool
	}{
		{name: "no name", contents: ""},
		{name: "two names", contents: "outbox_0123456789abcdef\nlegion_store_test_fedcba9876543210\n", want: []string{"outbox_0123456789abcdef", "legion_store_test_fedcba9876543210"}},
		{name: "a name without its newline", contents: "outbox_0123456789abcdef\nlegion_store_test_fedcba9876543210", wantError: true},
		{name: "a line that is not a name", contents: "outbox_0123456789abcdef\nrollback replay database outbox_0123456789abcdef\n", wantError: true},
		{name: "a suffix in upper case", contents: "outbox_0123456789ABCDEF\n", wantError: true},
		{name: "a suffix one digit short", contents: "outbox_0123456789abcde\n", wantError: true},
		{name: "an empty line", contents: "\n", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-"))
			if err := os.WriteFile(path, []byte(tc.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			databases := map[string]bool{}
			err := readReplayDatabases(path, databases)
			if tc.wantError {
				if err == nil {
					t.Errorf("readReplayDatabases(%q) = nil with %v, want an error", tc.contents, databases)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := slices.Sorted(maps.Keys(databases))
			want := slices.Sorted(slices.Values(tc.want))
			if !slices.Equal(got, want) {
				t.Errorf("names = %v, want %v", got, want)
			}
		})
	}
	if err := readReplayDatabases(filepath.Join(dir, "missing"), map[string]bool{}); err == nil {
		t.Error("readReplayDatabases read a file that does not exist")
	}
}

func gitRepository(t *testing.T, commits ...map[string]string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "user.name=test", "-c", "user.email=test@example.com",
			"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", args[0], err, output)
		}
	}
	run("init", "-q")
	for i, files := range commits {
		for name, content := range files {
			path := filepath.Join(dir, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		run("add", ".")
		run("commit", "-q", "--allow-empty", "-m", fmt.Sprintf("commit %d", i))
	}
	t.Chdir(dir)
}

func commitAt(t *testing.T, ref string) string {
	t.Helper()
	commit, err := git("rev-parse", "--verify", ref)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(commit))
}

var claimsReader = map[string]string{daemon + "/store/claims.go": "package store\n\nconst read = `select token from claims where token = $1`\n"}

const cloneMarker = "    rollback_replay.go:6: " + replayClone

const recordedProbe = daemon + "/internal/store/migrations/20990101000000_probe.up.sql"

const probeSQL = "create table probe (claim_token text primary key references claims (token) on delete cascade);\n" +
	"create trigger probe_fence after insert on probe for each row execute function probe_fence();\n"

var acceptedProbeRefusals = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^migration ` + regexp.QuoteMeta(recordedProbe) +
		`: cannot classify migration statement: create trigger probe_fence .*\nrecord finding: ` + regexp.QuoteMeta(probeTriggerFinding) +
		`\naccepted by record: the probe's audit$`),
	regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(recordedProbe+": public.probe adds a FOREIGN KEY referencing public.claims (previous release uses it at "+daemon+"/store/claims.go:3:") +
		`\d+\)\nrecord finding: ` + regexp.QuoteMeta(probeForeignKeyFinding) + `\naccepted by record: the probe's audit$`),
}

func fileSum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

const probeTriggerFinding = "CREATE TRIGGER probe_fence ON public.probe"

const probeForeignKeyFinding = "FOREIGN KEY public.probe REFERENCES public.claims (token)"

func probeRecord(sql string, previous ...string) acceptedMigration {
	return acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql), previous: previous,
		findings: []string{probeTriggerFinding, probeForeignKeyFinding}, reason: "the probe's audit"}
}

var probeMigrations = []migrations.Migration{{Version: 20990101000000, Name: "20990101000000_probe.up.sql", SQL: probeSQL}}

const (
	thisCommit = "the migrations this commit embeds"
	probeOnly  = "the probe's migration"
)

func recordMismatches(from string, all []migrations.Migration, record acceptedMigration) []string {
	i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == record.version })
	if i < 0 {
		return []string{fmt.Sprintf("record %d names a version not in %s", record.version, from)}
	}
	var problems []string
	if path := daemon + "/internal/store/migrations/" + all[i].Name; path != record.path {
		problems = append(problems, fmt.Sprintf("record %d names %s, want %s", record.version, record.path, path))
	}
	if sum := fileSum(all[i].SQL); sum != record.fileSHA256 {
		problems = append(problems, fmt.Sprintf("record %d holds SHA-256 %s, want %s, the SHA-256 of %s in %s", record.version, record.fileSHA256, sum, all[i].Name, from))
	}
	return problems
}

func useRecords(t *testing.T, records ...acceptedMigration) {
	t.Helper()
	shipped := acceptedMigrations
	t.Cleanup(func() { acceptedMigrations = shipped })
	acceptedMigrations = records
}

func assertProbeRefused(t *testing.T, out string, err error) {
	t.Helper()
	for _, want := range []string{"cannot classify migration statement: create trigger probe_fence", "public.probe adds a FOREIGN KEY referencing public.claims"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("check = %v, want the refusal %q", err, want)
		}
	}
	if strings.Contains(out, "accepted by record") {
		t.Errorf("output = %q, want no refusal accepted", out)
	}
}

// TestARecordAcceptsTheRefusalsOfTheExactMigrationItNames runs check on a candidate that adds the
// recorded migration, byte for byte, against the previous commit the record's audit read. Each
// refusal prints with the record's reason, the check passes, and with -replay it goes on to the replay.
func TestARecordAcceptsTheRefusalsOfTheExactMigrationItNames(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	var out strings.Builder
	if err := check(&out, "HEAD~1", "HEAD", runStandalone); err != nil {
		t.Errorf("check = %v, want the record to accept every refusal of %s", err, recordedProbe)
	}
	for _, accepted := range acceptedProbeRefusals {
		if !accepted.MatchString(out.String()) {
			t.Errorf("output = %q, want a match for %q", out.String(), accepted)
		}
	}
	t.Setenv("LEGION_TEST_PG_DSN", "")
	const replay = "rollback replay requires an isolated PostgreSQL server"
	if err := check(io.Discard, "HEAD~1", "HEAD", runWithReplay); err == nil || !strings.Contains(err.Error(), replay) {
		t.Errorf("check -replay = %v, want it to reach the replay, which stops with %q", err, replay)
	}
}

// TestARecordDoesNotAcceptAMigrationWithOneChangedByte runs check on a candidate whose migration
// differs from the recorded bytes in one byte: the check refuses as it does without a record, and
// says why the record does not accept the migration.
func TestARecordDoesNotAcceptAMigrationWithOneChangedByte(t *testing.T) {
	changed := strings.Replace(probeSQL, ";\n", "; ", 1)
	gitRepository(t, claimsReader, map[string]string{recordedProbe: changed})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", runStandalone)
	assertProbeRefused(t, out.String(), err)
	if want := "record 20990101000000 does not accept " + recordedProbe + ": its SHA-256 at the candidate is " + fileSum(changed); !strings.Contains(out.String(), want) {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

// TestASecondMigrationsRefusalStillStopsTheCheck runs check on a candidate that adds the recorded
// migration and a second migration with a refusal of its own, as main adds
// 20261230195906_claims_boot_relaunch_owed beside the taskway migration. The record accepts only the
// recorded migration's refusals, and the second migration's refusal still fails the check.
func TestASecondMigrationsRefusalStillStopsTheCheck(t *testing.T) {
	const second = daemon + "/internal/store/migrations/20990101000001_probe_owed.up.sql"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL, second: "alter table claims add column boot_relaunch_owed boolean not null;\n"})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", runStandalone)
	if want := second + ": adds a required column public.claims.boot_relaunch_owed without a non-null default"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want the second migration's refusal %q", err, want)
	}
	if err != nil && strings.Contains(err.Error(), recordedProbe) {
		t.Errorf("check = %v, want no refusal of the recorded migration %s", err, recordedProbe)
	}
	for _, accepted := range acceptedProbeRefusals {
		if !accepted.MatchString(out.String()) {
			t.Errorf("output = %q, want a match for %q", out.String(), accepted)
		}
	}
}

// TestARecordWhoseFileTheCandidateLacksFailsOnlyAReleaseOfMain runs the checks on a candidate that
// does not have the recorded migration, as a branch that left main before it. For a release of main,
// the records check fails and names the record. For any other build, the record is ignored: the
// records check and the migration check pass.
func TestARecordWhoseFileTheCandidateLacksFailsOnlyAReleaseOfMain(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{daemon + "/internal/store/migrations/20990101000001_probe_note.up.sql": "create table probe_note (note text);\n"})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	err := checkRecords(io.Discard, "HEAD", true)
	if want := "record 20990101000000 names " + recordedProbe + ", which candidate " + commitAt(t, "HEAD") + " does not have"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("checkRecords for a release of main = %v, want the refusal %q", err, want)
	}
	var out strings.Builder
	if err := checkRecords(&out, "HEAD", false); err != nil {
		t.Errorf("checkRecords for another build = %v, want nil", err)
	}
	if want := "candidate " + commitAt(t, "HEAD") + " is not a release of main"; !strings.Contains(out.String(), want) {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if err := check(io.Discard, "HEAD~1", "HEAD", runStandalone); err != nil {
		t.Errorf("check = %v, want nil: the record is ignored", err)
	}
}

// TestARecordWhosePathTheCandidateHoldsAsADirectoryFailsOnlyAReleaseOfMain runs the checks on a
// candidate that holds a directory, not a file, at the recorded path: a release of main fails as it
// does when the path is absent, and any other build ignores the record.
func TestARecordWhosePathTheCandidateHoldsAsADirectoryFailsOnlyAReleaseOfMain(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{recordedProbe + "/probe.sql": probeSQL})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	err := checkRecords(io.Discard, "HEAD", true)
	if want := "record 20990101000000 names " + recordedProbe + ", which candidate " + commitAt(t, "HEAD") + " does not have as a regular file"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("checkRecords for a release of main = %v, want the refusal %q", err, want)
	}
	if err := checkRecords(io.Discard, "HEAD", false); err != nil {
		t.Errorf("checkRecords for another build = %v, want nil", err)
	}
	if err := check(io.Discard, "HEAD~1", "HEAD", runStandalone); err != nil {
		t.Errorf("check = %v, want nil: the record is ignored", err)
	}
}

// TestTheSameCandidateMigrationAgainstAnUnqualifiedPreviousCommitRefuses runs check twice on one
// candidate whose new migration has the recorded bytes. Neither previous commit has the migration,
// as 41.28.0, 41.29.0 and 41.30.0 do not have the taskway migration. Against the commit the record
// names, the check passes. Against the earlier commit, which the record does not name, it refuses as
// it does without a record.
func TestTheSameCandidateMigrationAgainstAnUnqualifiedPreviousCommitRefuses(t *testing.T) {
	gitRepository(t, claimsReader, nil, map[string]string{recordedProbe: probeSQL})
	audited := commitAt(t, "HEAD~1")
	useRecords(t, probeRecord(probeSQL, audited))
	var out strings.Builder
	err := check(&out, "HEAD~2", "HEAD", runStandalone)
	assertProbeRefused(t, out.String(), err)
	if want := "record 20990101000000 does not accept " + recordedProbe + " against previous commit " + commitAt(t, "HEAD~2") + ": its audit read only " + audited; !strings.Contains(out.String(), want) {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if err := check(io.Discard, "HEAD~1", "HEAD", runStandalone); err != nil {
		t.Errorf("check against the audited commit = %v, want it to pass", err)
	}
}

// TestEachShippedRecordMatchesItsMigrationAtThisCommit reads the migration each compiled-in record
// names from the migrations this commit embeds: its path and SHA-256 are the record's. accepted.go may
// hold no record, so the test also compares the probe's record with the probe's migration, which it
// matches, and that record with another version, path or SHA-256, which the comparison must each refuse.
// Each compiled-in record takes exactly one of the two forms: the pause-task-starts record lists the
// previous releases its audit read, and the task fence record lists none and leaves the proof to the
// PostgreSQL replay.
func TestEachShippedRecordMatchesItsMigrationAtThisCommit(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled-in records: %d", len(acceptedMigrations))
	replayProved := map[int]bool{20270101200110: false, 20270102020259: true}
	for _, record := range acceptedMigrations {
		for _, problem := range recordMismatches(thisCommit, all, record) {
			t.Error(problem)
		}
		if err := record.malformed(); err != nil {
			t.Error(err)
		}
		if want, known := replayProved[record.version]; known && record.replayProvesNoSchemaChange != want {
			t.Errorf("record %d sets replayProvesNoSchemaChange %t, want %t", record.version, record.replayProvesNoSchemaChange, want)
		}
	}
	const copied = daemon + "/internal/store/migrations/20990101000002_probe_copy.up.sql"
	t.Run("the probe record", func(t *testing.T) {
		if problems := recordMismatches(probeOnly, probeMigrations, probeRecord(probeSQL)); len(problems) > 0 {
			t.Errorf("mismatches = %q, want none", problems)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*acceptedMigration)
		want   string
	}{
		{"another version", func(r *acceptedMigration) { r.version = 20990101000001 }, "record 20990101000001 names a version not in " + probeOnly},
		{"another path", func(r *acceptedMigration) { r.path = copied }, "record 20990101000000 names " + copied + ", want " + recordedProbe},
		{"another SHA-256", func(r *acceptedMigration) { r.fileSHA256 = fileSum(probeSQL + "\n") }, "record 20990101000000 holds SHA-256 " + fileSum(probeSQL+"\n") + ", want " + fileSum(probeSQL)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := probeRecord(probeSQL)
			tc.change(&record)
			problems := recordMismatches(probeOnly, probeMigrations, record)
			if len(problems) != 1 || !strings.HasPrefix(problems[0], tc.want) {
				t.Errorf("mismatches = %q, want %q", problems, tc.want)
			}
		})
	}
}

// TestARecordAcceptsOnlyTheFindingsItLists runs check on candidates whose recorded file has the
// record's SHA-256 and holds, beside the two findings the record lists, one more refusal: the check
// still refuses that one.
func TestARecordAcceptsOnlyTheFindingsItLists(t *testing.T) {
	for _, tc := range []struct{ name, extra, want string }{
		{"another trigger on the listed table", "create trigger probe_audit after delete on probe for each row execute function probe_fence();\n",
			"cannot classify migration statement: create trigger probe_audit"},
		{"the listed trigger name on another table", "create trigger probe_fence after insert on probe_copy for each row execute function probe_fence();\n",
			"cannot classify migration statement: create trigger probe_fence after insert on probe_copy"},
		{"the listed trigger a second time", "create trigger probe_fence after insert on probe for each row execute function probe_fence();\n",
			"cannot classify migration statement: create trigger probe_fence after insert on probe for"},
		{"a foreign key from another table", "create table probe_copy (claim_token text references claims (token));\n",
			"public.probe_copy adds a FOREIGN KEY referencing public.claims"},
		{"a foreign key to another column of the listed table", "create table probe (claim_issue text references claims (issue));\n",
			"public.probe adds a FOREIGN KEY referencing public.claims"},
		{"a drop of a column the previous release reads", "alter table claims drop column token;\n", "drops public.claims.token"},
		{"an index the check refuses", "create index probe_partial on probe (claim_token) where claim_token <> '';\n", "index probe_partial on public.probe has a WHERE predicate"},
		{"a data write", "delete from claims;\n", "cannot classify migration statement: delete from claims"},
		{"a parser failure", "create table (;\n", "cannot parse migration SQL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := probeSQL + tc.extra
			gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
			useRecords(t, probeRecord(sql, commitAt(t, "HEAD~1")))
			err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
		})
	}
}

// TestEachShippedRecordAcceptsEachOfItsFindingsOnce runs check, with -replay, on a candidate that adds
// a record's migration, with that record alone and a previous commit whose daemon reads claims. For a
// compiled-in record the migration is the one this commit embeds; for the probe's record it is probeSQL.
// A record of the first form gets that previous commit as the one its audit read; a record of the
// second form lists none. The record accepts each finding it lists, each on a line of its own, and the
// check goes on to the replay. The test runs for each compiled-in record and for the probe's record,
// whose two findings are the probe's trigger and foreign key, so it still runs a record while
// accepted.go holds none.
func TestEachShippedRecordAcceptsEachOfItsFindingsOnce(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, from string, list []migrations.Migration, record acceptedMigration) {
		i := slices.IndexFunc(list, func(m migrations.Migration) bool { return m.Version == record.version })
		if i < 0 {
			t.Fatalf("record %d names a version not in %s", record.version, from)
		}
		path := daemon + "/internal/store/migrations/" + list[i].Name
		if record.path != path {
			t.Fatalf("record %d names %s, want %s, its file in %s", record.version, record.path, path, from)
		}
		gitRepository(t, claimsReader, map[string]string{path: list[i].SQL})
		if !record.replayProvesNoSchemaChange {
			record.previous = []string{commitAt(t, "HEAD~1")}
		}
		useRecords(t, record)
		t.Setenv("LEGION_TEST_PG_DSN", "")
		var out strings.Builder
		err := check(&out, "HEAD~1", "HEAD", runWithReplay)
		if replay := "rollback replay requires an isolated PostgreSQL server in LEGION_TEST_PG_DSN"; err == nil || err.Error() != replay {
			t.Errorf("check -replay = %v, want only the replay's own refusal %q", err, replay)
		}
		if got, want := strings.Count(out.String(), "\naccepted by record: "+record.reason+"\n"), len(record.findings); got != want {
			t.Errorf("accepted findings = %d, want %d, each finding the record lists on a line of its own; output %q", got, want, out.String())
		}
	}
	t.Logf("compiled-in records: %d", len(acceptedMigrations))
	for _, record := range acceptedMigrations {
		t.Run(fmt.Sprintf("compiled-in record %d", record.version), func(t *testing.T) { run(t, thisCommit, all, record) })
	}
	t.Run("the probe record", func(t *testing.T) { run(t, probeOnly, probeMigrations, probeRecord(probeSQL)) })
}

// TestTheShippedTaskFenceRecordAcceptsItsTwoFindingsOnce runs check on a candidate that adds the task
// fence migration as this commit embeds it, against two previous commits that no record names. With
// no record, both of its statements refuse and print their findings. The shipped record names that
// file, its SHA-256 and the two findings, lists no previous release and sets
// replayProvesNoSchemaChange. With it, the check against each previous commit accepts each finding
// once and then refuses, since only the PostgreSQL replay can prove that the migration changes nothing
// in the schema of that release. With -replay, the check goes on to the replay.
func TestTheShippedTaskFenceRecordAcceptsItsTwoFindingsOnce(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == 20270102020259 })
	if i < 0 {
		t.Fatal("this commit embeds no migration 20270102020259")
	}
	sql := all[i].SQL
	if sum := fileSum(sql); sum != fileSum(taskFenceSQL) {
		t.Fatalf("20270102020259 has SHA-256 %s at this commit, want %s, the SHA-256 of taskFenceSQL", sum, fileSum(taskFenceSQL))
	}
	shipped := slices.IndexFunc(acceptedMigrations, func(r acceptedMigration) bool { return r.version == 20270102020259 })
	var record acceptedMigration
	if shipped >= 0 {
		record = acceptedMigrations[shipped]
	}
	gitRepository(t, claimsReader, nil, map[string]string{taskFencePath: sql})

	useRecords(t)
	err = check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	for _, want := range []string{"\nrecord finding: " + taskFenceSetFinding + "\n", "\nrecord finding: " + taskFenceDoFinding} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("check with no record = %v, want the refusal %q", err, want)
		}
	}

	if shipped < 0 {
		t.Fatal("no compiled-in record of 20270102020259_task_fence_triggers")
	}
	if record.path != taskFencePath || record.fileSHA256 != fileSum(sql) {
		t.Errorf("record names %s at SHA-256 %s, want %s at %s", record.path, record.fileSHA256, taskFencePath, fileSum(sql))
	}
	if len(record.previous) != 0 || !record.replayProvesNoSchemaChange {
		t.Errorf("record lists previous commits %q and sets replayProvesNoSchemaChange %t, want no previous commit and true", record.previous, record.replayProvesNoSchemaChange)
	}
	if want := []string{taskFenceSetFinding, taskFenceDoFinding}; !slices.Equal(record.findings, want) {
		t.Errorf("record findings = %q, want %q", record.findings, want)
	}
	useRecords(t, record)
	for _, previous := range []string{"HEAD~2", "HEAD~1"} {
		var out strings.Builder
		err := check(&out, previous, "HEAD", runStandalone)
		want := "record 20270102020259 requires PostgreSQL replay to prove that migration " + taskFencePath +
			" changes nothing in the schema of previous release " + commitAt(t, previous)
		if err == nil || err.Error() != want {
			t.Errorf("check against %s with the shipped record = %v, want only the refusal %q", previous, err, want)
		}
		if got := strings.Count(out.String(), "\naccepted by record: "+record.reason+"\n"); got != 2 {
			t.Errorf("accepted findings against %s = %d, want 2: the SET and the DO block, each once; output %q", previous, got, out.String())
		}
	}
	t.Setenv("LEGION_TEST_PG_DSN", "")
	if err, want := check(io.Discard, "HEAD~2", "HEAD", runWithReplay), "rollback replay requires an isolated PostgreSQL server in LEGION_TEST_PG_DSN"; err == nil || err.Error() != want {
		t.Errorf("check -replay with the shipped record = %v, want only the replay's own refusal %q", err, want)
	}
}

// TestARecordDoesNotAcceptItsBytesUnderAnotherName runs check on a candidate that adds the recorded
// migration and a copy of its bytes under another name: the record accepts only the file it names.
func TestARecordDoesNotAcceptItsBytesUnderAnotherName(t *testing.T) {
	const copied = daemon + "/internal/store/migrations/20990101000002_probe_copy.up.sql"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL, copied: probeSQL})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	for _, want := range []string{"migration " + copied + ": cannot classify migration statement: create trigger probe_fence", copied + ": public.probe adds a FOREIGN KEY"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("check = %v, want the refusal %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), recordedProbe) {
		t.Errorf("check = %v, want no refusal of the recorded migration %s", err, recordedProbe)
	}
}

// TestTheRecordsCheckFailsOnlyWhenAReleaseOfMainLacksARecordsFile runs checkRecords, the check the
// release wrapper runs before it skips a candidate that adds no migration. Only a release of main
// fails for a missing file; a test image of a branch that left main before the recorded migration
// passes.
func TestTheRecordsCheckFailsOnlyWhenAReleaseOfMainLacksARecordsFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		files   map[string]string
		release bool
		want    string
	}{
		{"a release of main with the recorded file", map[string]string{recordedProbe: probeSQL}, true, ""},
		{"a release of main without the recorded file", claimsReader, true, "record 20990101000000 names " + recordedProbe},
		{"another build with the recorded file", map[string]string{recordedProbe: probeSQL}, false, ""},
		{"another build without the recorded file", claimsReader, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, tc.files)
			useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD")))
			err := checkRecords(io.Discard, "HEAD", tc.release)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkRecords = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestASecondMigrationsClassificationRefusalStillStopsTheCheck runs check on a candidate that adds the
// recorded migration and a second migration whose trigger draws a classification refusal of its own.
// The record accepts only the recorded file's findings, and the second file's refusal fails the check.
func TestASecondMigrationsClassificationRefusalStillStopsTheCheck(t *testing.T) {
	const second = daemon + "/internal/store/migrations/20990101000001_probe_fence.up.sql"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL,
		second: "create trigger probe_second_fence after insert on probe for each row execute function probe_fence();\n"})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", runStandalone)
	if want := "migration " + second + ": cannot classify migration statement: create trigger probe_second_fence"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want the second migration's refusal %q", err, want)
	}
	if err != nil && strings.Contains(err.Error(), recordedProbe) {
		t.Errorf("check = %v, want no refusal of the recorded migration %s", err, recordedProbe)
	}
	for _, accepted := range acceptedProbeRefusals {
		if !accepted.MatchString(out.String()) {
			t.Errorf("output = %q, want a match for %q", out.String(), accepted)
		}
	}
}

// TestARecordDoesNotAcceptItsOwnFilesIndexRefusal runs check without -replay on a recorded migration
// that also creates an index. The record accepts the two findings it lists, and the index refusal stands.
// A static run of the same check passes and leaves the index to the replay.
func TestARecordDoesNotAcceptItsOwnFilesIndexRefusal(t *testing.T) {
	sql := probeSQL + "create index probe_claim on probe (claim_token);\n"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
	useRecords(t, probeRecord(sql, commitAt(t, "HEAD~1")))
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", runStandalone)
	if want := "requires PostgreSQL replay to prove column bounds in the previous release"; err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "probe_claim") {
		t.Errorf("check = %v, want the index refusal of probe_claim %q", err, want)
	}
	if got := strings.Count(out.String(), "\naccepted by record: the probe's audit\n"); got != 2 {
		t.Errorf("accepted findings = %d, want 2; output %q", got, out.String())
	}
	out.Reset()
	if err := check(&out, "HEAD~1", "HEAD", runStatic); err != nil {
		t.Errorf("check --static = %v, want a pass that leaves the index of probe_claim to the replay", err)
	}
	if want := "\nneeds the replay: migration " + recordedProbe + ": B-tree index probe_claim on public.probe requires PostgreSQL replay"; !strings.Contains(out.String(), want) {
		t.Errorf("check --static output = %q, want %q", out.String(), want)
	}
}

// TestARecordWhoseFileIsNotNewDoesNotFailTheCheck runs check on a candidate that adds another
// migration and holds the recorded file, which the previous commit already has, as after the release
// that ships the recorded migration. The record is not stale, and the check passes.
func TestARecordWhoseFileIsNotNewDoesNotFailTheCheck(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL},
		map[string]string{daemon + "/internal/store/migrations/20990101000001_probe_note.up.sql": "create table probe_note (note text);\n"})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	if err := check(io.Discard, "HEAD~1", "HEAD", runStandalone); err != nil {
		t.Errorf("check = %v, want a pass: the candidate holds the recorded file, which is not new", err)
	}
}

// TestARecordDoesNotAcceptItsTriggerNameOnAnotherTable runs check on a recorded file whose only
// trigger has the listed trigger's name on another table. The record does not list that trigger.
func TestARecordDoesNotAcceptItsTriggerNameOnAnotherTable(t *testing.T) {
	sql := "create table probe (claim_token text primary key references claims (token) on delete cascade);\n" +
		"create trigger probe_fence after insert on probe_copy for each row execute function probe_fence();\n"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
	useRecords(t, probeRecord(sql, commitAt(t, "HEAD~1")))
	err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	if want := "cannot classify migration statement: create trigger probe_fence after insert on probe_copy"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want the refusal %q", err, want)
	}
}

// TestARecordDoesNotAcceptAForeignKeyToAnotherColumnOfItsTable runs check on a recorded file whose
// only foreign key references claims (issue). The record lists only a foreign key to claims (token).
func TestARecordDoesNotAcceptAForeignKeyToAnotherColumnOfItsTable(t *testing.T) {
	sql := "create table probe (claim_issue text references claims (issue));\n" +
		"create trigger probe_fence after insert on probe for each row execute function probe_fence();\n"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
	useRecords(t, probeRecord(sql, commitAt(t, "HEAD~1")))
	err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	if want := "public.probe adds a FOREIGN KEY referencing public.claims"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want the refusal %q", err, want)
	}
}

// TestARecordedPathThatIsASymlinkIsNotARegularFile gives listsRegularFile the git ls-tree entry of a
// symbolic link (mode 120000) at the recorded path. The two regular-file modes are the controls.
func TestARecordedPathThatIsASymlinkIsNotARegularFile(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]bool{"100644": true, "100755": true, "120000": false} {
		listed := mode + " blob 1d3c6f2a8b0e4c5d6e7f8091a2b3c4d5e6f70819\t" + recordedProbe + "\x00"
		if got := listsRegularFile(listed, recordedProbe); got != want {
			t.Errorf("listsRegularFile(%q) = %v, want %v", listed, got, want)
		}
	}
}

// taskFenceSQL is #18058's 20270102020259_task_fence_triggers.up.sql, byte for byte
// (SHA-256 b8189b608e9ede7d94569e5b3b16371e9b5d17dc7cca183c3bec45dab1300602): a SET and a DO
// block that the classifier refuses, neither a CREATE TRIGGER.
const taskFenceSQL = `-- 20270102020259_task_fence_triggers.up.sql — the fence triggers of the task workflow tables, made where they are missing.
--
-- 20261228153458_task_workflow_imports and 20261228153502_task_launch_custody carry no way back, so a
-- rollback keeps them recorded with their six tables, and a roll forward does not apply them again.
-- The way back of 20261222035058_tree_fence drops legion_tree_fence() with cascade, and with it the
-- fence triggers of these tables. This migration makes each of the twelve that is missing, as those
-- two migrations make them. Its way back deletes only its version row, so a rollback below it leaves
-- it unrecorded, and each roll forward that reaches it applies it again, also one that passes through
-- a release in between, and on a store that an earlier release rolled forward without it.
--
-- It makes the triggers in tries, as 20261222035058_tree_fence does: lock_timeout ends one lock wait
-- at 500 ms, the try rolls back to its savepoint, and the next try starts after a pause that doubles
-- from 100 ms to at most 2 s. A lock timeout at or after 15 s fails the migration with SQLSTATE 55P03,
-- and the daemon's restart retries the boot.
--
-- begin;
-- delete from schema_version where version = 20270102020259;
-- commit;
set local lock_timeout = '500ms';

do $fence$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
  fenced text;
begin
  loop
    begin
      foreach fenced in array array['task_workflow_imports', 'task_workflow_import_reports', 'task_workflow_continuations',
        'task_issue_custody', 'task_take_requests', 'task_agent_launches']
      loop
        if not exists (select from pg_trigger where tgrelid = fenced::regclass and tgname = fenced || '_tree_fence') then
          execute format('create trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(%L, %L)',
            fenced || '_tree_fence', fenced, 'issue', 'issue');
        end if;
        if not exists (select from pg_trigger where tgrelid = fenced::regclass and tgname = fenced || '_truncate_fence') then
          execute format('create trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
            fenced || '_truncate_fence', fenced);
        end if;
      end loop;
      return;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;
end $fence$;
`

const taskFencePath = daemon + "/internal/store/migrations/20270102020259_task_fence_triggers.up.sql"

// The findings of taskFenceSQL's two statements: each statement's kind and the SHA-256 of its text,
// computed outside the checker. The SET's text starts at the file's first byte, header included.
const (
	taskFenceSetFinding = "SET sha256:999f6cb5dc218e462c2d512f465d13c20ba8dba0623238a0786fe35cc98bc4b8"
	taskFenceDoFinding  = "DO sha256:77064bd18b5c5fac6ab77152a1fdfca5d01542981ffca0aefc25affb5c1eb47d"
)

const taskFenceDo = "do $fence$"

func taskFenceRecord(sql string, previous ...string) acceptedMigration {
	return acceptedMigration{version: 20270102020259, path: taskFencePath, fileSHA256: fileSum(sql), previous: previous,
		findings: []string{taskFenceSetFinding, taskFenceDoFinding}, reason: "the task fence audit"}
}

// TestEachRefusedStatementPrintsItsRecordFinding runs check on #18058's task fence migration with no
// record. Both statements refuse, and each refusal prints the finding a record lists to accept it.
func TestEachRefusedStatementPrintsItsRecordFinding(t *testing.T) {
	if got := fileSum(taskFenceSQL); got != "b8189b608e9ede7d94569e5b3b16371e9b5d17dc7cca183c3bec45dab1300602" {
		t.Fatalf("taskFenceSQL has SHA-256 %s, not #18058's file", got)
	}
	gitRepository(t, claimsReader, map[string]string{taskFencePath: taskFenceSQL})
	useRecords(t)
	err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	for _, want := range []string{
		"cannot classify migration statement: -- 20270102020259_task_fence_triggers.up.sql",
		"set local lock_timeout = '500ms';\nrecord finding: " + taskFenceSetFinding + "\n",
		"cannot classify migration statement: " + taskFenceDo,
		"end $fence$;\nrecord finding: " + taskFenceDoFinding,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("check = %v, want %q", err, want)
		}
	}
}

// TestARecordAcceptsTheTaskFenceStatementsByTheirFindings runs check on #18058's task fence migration
// with a record of its file, its previous commit and the two findings. The record accepts both.
func TestARecordAcceptsTheTaskFenceStatementsByTheirFindings(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{taskFencePath: taskFenceSQL})
	useRecords(t, taskFenceRecord(taskFenceSQL, commitAt(t, "HEAD~1")))
	var out strings.Builder
	if err := check(&out, "HEAD~1", "HEAD", runStandalone); err != nil {
		t.Errorf("check = %v, want the record to accept both statements", err)
	}
	for _, finding := range []string{taskFenceSetFinding, taskFenceDoFinding} {
		if want := "\nrecord finding: " + finding + "\naccepted by record: the task fence audit\n"; !strings.Contains(out.String(), want) {
			t.Errorf("output = %q, want %q", out.String(), want)
		}
	}
}

// TestARecordOfTwoFindingsDoesNotAcceptAnotherStatement runs check on files that differ from #18058's
// task fence migration under a record whose SHA-256 is the changed file's and whose findings are the
// original two: one more refused statement, a changed DO body, and the DO block a second time. The
// record accepts only the statements whose text it lists, each once.
func TestARecordOfTwoFindingsDoesNotAcceptAnotherStatement(t *testing.T) {
	doBlock := taskFenceSQL[strings.Index(taskFenceSQL, taskFenceDo):]
	for _, tc := range []struct {
		name, sql, want string
		accepted        int
	}{
		{"one more refused statement", taskFenceSQL + "set local statement_timeout = '5s';\n",
			"cannot classify migration statement: set local statement_timeout = '5s';\nrecord finding: SET sha256:", 2},
		{"a changed DO body", strings.Replace(taskFenceSQL, "pause := least(pause * 2, 2);", "pause := least(pause * 2, 4);", 1),
			"cannot classify migration statement: " + taskFenceDo, 1},
		{"the DO block a second time", taskFenceSQL + doBlock,
			"cannot classify migration statement: " + taskFenceDo, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{taskFencePath: tc.sql})
			useRecords(t, taskFenceRecord(tc.sql, commitAt(t, "HEAD~1")))
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
			if got := strings.Count(out.String(), "\naccepted by record: the task fence audit\n"); got != tc.accepted {
				t.Errorf("accepted findings = %d, want %d; output %q", got, tc.accepted, out.String())
			}
		})
	}
}

// TestACheckAfterARefusedStatementRefusesOnItsOwn classifies #18041's statement after a refused
// statement that a record could accept. A SET or a DO block earlier in its migration, or a lasting
// statement of an earlier migration, can change how PostgreSQL reads the CHECK, so the CHECK refuses
// with its own statement's finding, in place of what the evaluator reads, also where the evaluator
// cannot decide it. A CHECK the evaluator reads as false for its default keeps that refusal, which
// has no finding, also where an AND joins the false part with a part the evaluator cannot decide;
// the statement's finding covers only its other columns, and the other refusals of a column with a
// false CHECK stay. A CREATE TRIGGER before it, or a SET after it, changes nothing.
func TestACheckAfterARefusedStatementRefusesOnItsOwn(t *testing.T) {
	t.Parallel()
	const addColumn = "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);"
	const addFalse = "alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0);"
	const addUndecided = "alter table issues add column links_seq bigint not null default 0 check (links_seq >= abs(-1));"
	const addFalseAndTrue = "alter table issues add column a bigint not null default -1 check (a >= 0), add column b bigint not null default 0 check (b >= 0);"
	const addFalseAndUndecided = "alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0 and abs(links_seq) >= 0);"
	const addUndecidedAndFalse = "alter table issues add column links_seq bigint not null default -1 check (abs(links_seq) >= 0 and links_seq >= 0);"
	const addTrueAndUndecided = "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0 and abs(links_seq) >= 0);"
	const addFalseOrUndecided = "alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0 or abs(links_seq) >= 0);"
	const addFalseUndecidedAndTrue = "alter table issues add column a bigint not null default -1 check (a >= 0) check (a >= abs(0)), add column b bigint not null default 0 check (b >= 0);"
	const set = "set local search_path = public, pg_catalog;"
	const do = "do $$ begin end $$;"
	after := func(columns, statement string) string {
		return "adds a CHECK constraint to " + columns + " after the refused statement " + statement + ", which can change how PostgreSQL reads the CHECK"
	}
	const falseForDefault = "adds a CHECK constraint to public.issues.links_seq that is false for its default -1"
	type change struct{ risk, finding string }
	for _, tc := range []struct {
		name, before, alter, then, earlier string
		want                               []change
	}{
		{"a SET before it", set, addColumn, "", "", []change{{after("public.issues.links_seq", "SET sha256:"+fileSum(set)), "ALTER TABLE sha256:" + fileSum(addColumn)}}},
		{"a DO block before it", do, addColumn, "", "", []change{{after("public.issues.links_seq", "DO sha256:"+fileSum(do)), "ALTER TABLE sha256:" + fileSum(addColumn)}}},
		{"a DO block before a CHECK the evaluator cannot decide", do, addUndecided, "", "", []change{{after("public.issues.links_seq", "DO sha256:"+fileSum(do)), "ALTER TABLE sha256:" + fileSum(addUndecided)}}},
		{"a SET before a CHECK the evaluator reads as false", set, addFalse, "", "", []change{{falseForDefault, ""}}},
		{"a DO block before a CHECK the evaluator reads as false", do, addFalse, "", "", []change{{falseForDefault, ""}}},
		{"a DO block before a false CHECK and a CHECK the evaluator passes", do, addFalseAndTrue, "", "", []change{
			{"adds a CHECK constraint to public.issues.a that is false for its default -1", ""},
			{after("public.issues.b", "DO sha256:"+fileSum(do)), "ALTER TABLE sha256:" + fileSum(addFalseAndTrue)},
		}},
		{"a lasting statement of an earlier migration", "", addColumn, "", "the refused statement DO sha256:00 in earlier.up.sql", []change{{after("public.issues.links_seq", "DO sha256:00 in earlier.up.sql"), "ALTER TABLE sha256:" + fileSum(addColumn)}}},
		{"a lasting statement of an earlier migration before a CHECK the evaluator reads as false", "", addFalse, "", "the refused statement DO sha256:00 in earlier.up.sql", []change{{falseForDefault, ""}}},
		{"a SET before a false part an AND joins with a part the evaluator cannot decide", set, addFalseAndUndecided, "", "", []change{{falseForDefault, ""}}},
		{"a SET before a false part an AND joins after a part the evaluator cannot decide", set, addUndecidedAndFalse, "", "", []change{{falseForDefault, ""}}},
		{"a DO block before a true part an AND joins with a part the evaluator cannot decide", do, addTrueAndUndecided, "", "", []change{{after("public.issues.links_seq", "DO sha256:"+fileSum(do)), "ALTER TABLE sha256:" + fileSum(addTrueAndUndecided)}}},
		{"a DO block before a false part an OR joins with a part the evaluator cannot decide", do, addFalseOrUndecided, "", "", []change{{after("public.issues.links_seq", "DO sha256:"+fileSum(do)), "ALTER TABLE sha256:" + fileSum(addFalseOrUndecided)}}},
		{"a DO block before a column with a false and an undecided CHECK and a column whose CHECK the evaluator passes", do, addFalseUndecidedAndTrue, "", "", []change{
			{"adds a CHECK constraint to public.issues.a that is false for its default -1", ""},
			{"adds a CHECK constraint to public.issues.a whose result for its default the rollback check cannot decide: it calls abs", ""},
			{after("public.issues.b", "DO sha256:"+fileSum(do)), "ALTER TABLE sha256:" + fileSum(addFalseUndecidedAndTrue)},
		}},
		{"a CREATE TRIGGER before it", "create trigger probe_fence after insert on probe for each row execute function probe_fence();", addColumn, "", "", nil},
		{"a SET after it", "", addColumn, set, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, _ := classifyMigration(strings.TrimSpace(tc.before+"\n"+tc.alter+"\n"+tc.then), tc.earlier)
			var got []change
			for _, c := range result.changes {
				got = append(got, change{c.description(), c.finding})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("changes = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestOnlyARefusedStatementThatCanOutlastItsMigrationReachesTheNext classifies one refused statement
// of each kind. A SET or RESET ends with its migration, whose session ends with DISCARD ALL, and a
// CREATE TRIGGER changes no type or operator, so none reaches a later migration. A DO block can.
func TestOnlyARefusedStatementThatCanOutlastItsMigrationReachesTheNext(t *testing.T) {
	t.Parallel()
	const do = "do $$ begin end $$;"
	for sql, want := range map[string]string{
		"set local lock_timeout = '1s';": "",
		"reset search_path;":             "",
		"create trigger probe_fence after insert on probe for each row execute function probe_fence();": "",
		do: "the refused statement DO sha256:" + fileSum(do),
	} {
		result, err := classifyMigration(sql, "")
		if err == nil {
			t.Errorf("classifyMigration(%q) = nil, want a refusal", sql)
		}
		if result.lasting != want {
			t.Errorf("classifyMigration(%q).lasting = %q, want %q", sql, result.lasting, want)
		}
	}
}

// TestALastingRefusalOfOneMigrationRefusesALaterMigrationsCheck runs check on a candidate whose first
// new migration holds a statement that a record accepts and whose second adds a CHECKed column. After
// a DO block #18041's CHECK refuses, also when git lists the second migration first, and asks for a
// record of its own: a record of the second migration that lists its ALTER TABLE statement's finding
// accepts it. A CHECK the evaluator reads as false for its default stays refused with no finding,
// also under that record of its exact file. After a SET, which ends with its migration, #18041's
// CHECK passes. A column of a type that can be a domain refuses like a DO block, since the domain's
// CHECK runs when PostgreSQL adds the column.
func TestALastingRefusalOfOneMigrationRefusesALaterMigrationsCheck(t *testing.T) {
	const first = daemon + "/internal/store/migrations/20990101000000_probe_first.up.sql"
	const second = daemon + "/internal/store/migrations/20990101000001_probe_links_seq.up.sql"
	const addColumn = "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);"
	const addFalse = "alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0);"
	const do = "do $$ begin end $$;"
	const domain = "alter table issues add column probe_positive public.positive_int;"
	doFinding := "DO sha256:" + fileSum(do)
	domainFinding := "ALTER TABLE sha256:" + fileSum(domain)
	refusedAfter := func(finding, alter string) string {
		return second + ": adds a CHECK constraint to public.issues.links_seq after the refused statement " + finding + " in " + first +
			", which can change how PostgreSQL reads the CHECK\nrecord finding: ALTER TABLE sha256:" + fileSum(alter)
	}
	refused := func(alter string) string { return refusedAfter(doFinding, alter) }
	falseForDefault := second + ": adds a CHECK constraint to public.issues.links_seq that is false for its default -1"
	for _, tc := range []struct {
		name, statement, finding, alter string
		recordCheck, reversed           bool
		want                            string
	}{
		{"a DO block", do, doFinding, addColumn, false, false, refused(addColumn)},
		{"a DO block, with git listing the second migration first", do, doFinding, addColumn, false, true, refused(addColumn)},
		{"a DO block, and a record of the CHECK", do, doFinding, addColumn, true, false, ""},
		{"a DO block, and a CHECK the evaluator reads as false", do, doFinding, addFalse, false, false, falseForDefault},
		{"a DO block, and a record of a CHECK the evaluator reads as false", do, doFinding, addFalse, true, false, falseForDefault},
		{"a SET", "set local lock_timeout = '1s';", "SET sha256:" + fileSum("set local lock_timeout = '1s';"), addColumn, false, false, ""},
		{"a column of a type that can be a domain", domain, domainFinding, addColumn, false, false, refusedAfter(domainFinding, addColumn)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{first: tc.statement + "\n", second: tc.alter + "\n"})
			if tc.reversed {
				order := filepath.Join(t.TempDir(), "order")
				if err := os.WriteFile(order, []byte("*_probe_links_seq.up.sql\n*_probe_first.up.sql\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "diff.orderFile")
				t.Setenv("GIT_CONFIG_VALUE_0", order)
				listed, err := git("diff", "--name-only", "HEAD~1", "HEAD")
				if err != nil || !strings.HasPrefix(string(listed), second+"\n") {
					t.Fatalf("git diff lists %q (%v), want %s first: the control must reverse git's order", listed, err, second)
				}
			}
			previous := []string{commitAt(t, "HEAD~1")}
			records := []acceptedMigration{{version: 20990101000000, path: first, fileSHA256: fileSum(tc.statement + "\n"), previous: previous,
				findings: []string{tc.finding}, reason: "the first probe's audit"}}
			if tc.recordCheck {
				records = append(records, acceptedMigration{version: 20990101000001, path: second, fileSHA256: fileSum(tc.alter + "\n"), previous: previous,
					findings: []string{"ALTER TABLE sha256:" + fileSum(tc.alter)}, reason: "the second probe's audit"})
			}
			useRecords(t, records...)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil {
					t.Errorf("check = %v, want it to pass; output %q", err, out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want %q", err, tc.want)
			}
			if err != nil && !strings.Contains(tc.want, "record finding:") && strings.Contains(err.Error(), "record finding: ALTER TABLE") {
				t.Errorf("check = %v, want no record finding for the ALTER TABLE statement", err)
			}
			if strings.Contains(out.String(), "accepted by record: the second probe's audit") {
				t.Errorf("output = %q, want the second migration's record to accept nothing", out.String())
			}
		})
	}
}

// TestMigrationOrderIsTheVersionOrder sorts migration paths that byte order would put otherwise.
func TestMigrationOrderIsTheVersionOrder(t *testing.T) {
	t.Parallel()
	const dir = daemon + "/internal/store/migrations/"
	got := migrationOrder([]string{dir + "20261231000000_b.up.sql", "", dir + "9_a.up.sql", dir + "0052_c.up.sql"})
	if want := []string{dir + "9_a.up.sql", dir + "0052_c.up.sql", dir + "20261231000000_b.up.sql"}; !slices.Equal(got, want) {
		t.Errorf("migrationOrder = %q, want %q", got, want)
	}
}

// TestARecordWithAnEmptyFindingDoesNotAcceptAChangeWithoutOne runs check on a migration whose refusal
// has no finding, under a malformed record of its exact file that lists the empty finding.
func TestARecordWithAnEmptyFindingDoesNotAcceptAChangeWithoutOne(t *testing.T) {
	const sql = "alter table claims alter column session_agent set not null;\n"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
	useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql), previous: []string{commitAt(t, "HEAD~1")},
		findings: []string{""}, reason: "the probe's audit"})
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", runStandalone)
	if want := "requires a non-null value for public.claims.session_agent"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want the refusal %q", err, want)
	}
	if strings.Contains(out.String(), "accepted by record") {
		t.Errorf("output = %q, want no refusal accepted", out.String())
	}
}

// TestAStatementsFindingCoversItsExactText classifies refused statements whose text has edges: a
// final statement with no semicolon, whose identifier ends in a no-break space (U+00A0) that
// PostgreSQL reads as part of it; empty statements before the first; and a final statement with no
// semicolon after another. Each finding is the SHA-256 of the statement's text without the ASCII
// white space at its ends.
func TestAStatementsFindingCoversItsExactText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql, text string }{
		{"a no-break space that ends an identifier", "SET application_name TO probe\u00a0\n", "SET application_name TO probe\u00a0"},
		{"empty statements before the first", ";\n;\nset local lock_timeout = '1s';\n", "set local lock_timeout = '1s';"},
		{"a final statement with no semicolon", "alter table claims add column note text;\nset local lock_timeout = '1s'\n", "set local lock_timeout = '1s'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classifyMigration(tc.sql, "")
			if err == nil || len(result.refusals) != 1 {
				t.Fatalf("classifyMigration = %v with %d refusals, want one", err, len(result.refusals))
			}
			if want := "SET sha256:" + fileSum(tc.text); result.refusals[0].finding != want {
				t.Errorf("finding = %q, want %q, the SHA-256 of %q", result.refusals[0].finding, want, tc.text)
			}
		})
	}
}

// TestUnrecordedRefusalsPrintTheirFindings runs check on the probe migration with no record. The
// foreign key and trigger refusals each print the finding that a record would list.
func TestUnrecordedRefusalsPrintTheirFindings(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL})
	useRecords(t)
	err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`public\.probe adds a FOREIGN KEY referencing public\.claims[^\n]*\nrecord finding: ` + regexp.QuoteMeta(probeForeignKeyFinding) + `(\n|$)`),
		regexp.MustCompile(`create trigger probe_fence [^\n]*\nrecord finding: ` + regexp.QuoteMeta(probeTriggerFinding) + `(\n|$)`),
	} {
		if err == nil || !want.MatchString(err.Error()) {
			t.Errorf("check = %v, want a match for %q", err, want)
		}
	}
}

// TestNoRecordAcceptsAStatementThatChangesTheSearchPath runs check on one statement at a time under
// a record of its exact file that lists the statement's finding: its kind and the SHA-256 of its
// text. A statement that sets the search path, for its session or for later ones, or names a system
// catalog as the target of a write (the catalogs hold the settings sessions start with and the
// operators a CHECK uses), or a name without a schema that PostgreSQL can find in pg_catalog,
// refuses with no finding, and the record accepts nothing. So does a DO block or function body that
// names search_path, whose effect the check cannot read. A statement that sets another setting, a
// write to a store or pg_temp table, a read of a catalog, and a function's own SET search_path
// clause, which applies only while the function runs, are accepted as before.
func TestNoRecordAcceptsAStatementThatChangesTheSearchPath(t *testing.T) {
	const body = "has a body that names search_path, whose effect the rollback check cannot read"
	const roleSetting = "writes the system catalog pg_catalog.pg_db_role_setting"
	unqualified := func(name string) string {
		return "writes " + name + ", a name without a schema that can be a system catalog's (write the schema of a table that is not one)"
	}
	for _, tc := range []struct{ name, sql, kind, reason string }{
		{"SET", "set search_path = public, pg_catalog;", "SET", "sets or resets search_path"},
		{"SET LOCAL", "set local search_path = public, pg_catalog;", "SET", "sets or resets search_path"},
		{"SET SCHEMA", "set schema 'public';", "SET", "sets or resets search_path"},
		{"a quoted name in another case", `set "Search_Path" = public, pg_catalog;`, "SET", "sets or resets search_path"},
		{"RESET", "reset search_path;", "SET", "sets or resets search_path"},
		{"RESET ALL", "reset all;", "SET", "sets or resets search_path"},
		{"set_config", "select set_config('search_path', 'public, pg_catalog', true);", "SELECT", "calls set_config on search_path"},
		{"set_config with its schema and another case", "select pg_catalog.set_config('SEARCH_PATH', 'public', false);", "SELECT", "calls set_config on search_path"},
		{"set_config with a setting name that is not a literal", "select set_config(name, 'public', true) from (values ('search_path')) as v (name);", "SELECT", "calls set_config with a setting name that is not a literal"},
		{"ALTER ROLE", "alter role legion set search_path = public, pg_catalog;", "ALTER ROLE SET", "sets or resets the search_path that later sessions start with"},
		{"ALTER ROLE IN DATABASE RESET", "alter role legion in database legion reset search_path;", "ALTER ROLE SET", "sets or resets the search_path that later sessions start with"},
		{"ALTER DATABASE", "alter database legion set search_path = public, pg_catalog;", "ALTER DATABASE SET", "sets or resets the search_path that later sessions start with"},
		{"ALTER SYSTEM", "alter system set search_path = public, pg_catalog;", "ALTER SYSTEM", "sets or resets the search_path that later sessions start with"},
		{"an UPDATE of pg_settings", "update pg_settings set setting = 'public, pg_catalog' where name = 'search_path';", "UPDATE", unqualified("pg_settings")},
		{"an UPDATE of pg_db_role_setting", "update pg_catalog.pg_db_role_setting set setconfig = array['search_path=public, pg_catalog'] where setdatabase = 0;", "UPDATE", roleSetting},
		{"an INSERT into pg_db_role_setting", "insert into pg_db_role_setting (setdatabase, setrole, setconfig) values (0, 10, array['search_path=public']);", "INSERT", unqualified("pg_db_role_setting")},
		{"an INSERT into a table without a schema whose name starts with pg_", "insert into pg_probe values (1);", "INSERT", unqualified("pg_probe")},
		{"a DELETE from pg_db_role_setting", "delete from pg_catalog.pg_db_role_setting;", "DELETE", roleSetting},
		{"a MERGE into pg_db_role_setting", "merge into pg_catalog.pg_db_role_setting s using (values (0::oid)) as v (d) on s.setdatabase = v.d when matched then delete;", "MERGE", roleSetting},
		{"a TRUNCATE of pg_db_role_setting", "truncate pg_catalog.pg_db_role_setting;", "TRUNCATE", roleSetting},
		{"a COPY into pg_db_role_setting", "copy pg_catalog.pg_db_role_setting from '/dev/null';", "COPY", roleSetting},
		{"an UPDATE of pg_operator in a WITH clause", "with changed as (update pg_catalog.pg_operator set oprcode = 'int8lt'::regproc where oprname = '>=' returning 1) select count(*) from changed;", "SELECT", "writes the system catalog pg_catalog.pg_operator"},
		{"a DO block", "do $$ begin perform set_config('search_path', 'public', false); end $$;", "DO", body},
		{"a DO block that only reads search_path", "do $$ begin raise notice '%', current_setting('search_path'); end $$;", "DO", body},
		{"a function body", "create function probe_path() returns void language plpgsql as $$ begin set local search_path = public; end $$;", "CREATE FUNCTION", body},
		{"control: SET of another setting", "set local lock_timeout = '1s';", "SET", ""},
		{"control: set_config of another setting", "select set_config('lock_timeout', '1s', true);", "SELECT", ""},
		{"control: ALTER ROLE of another setting, which the code leaves to the record though CONTRIBUTING bars a record of it", "alter role legion set lock_timeout = '1s';", "ALTER ROLE SET", ""},
		{"control: a DO block that sets another setting", "do $$ begin perform set_config('lock_timeout', '1s', true); end $$;", "DO", ""},
		{"control: a function's SET search_path clause", "create function probe_path() returns void language plpgsql set search_path = pg_catalog, public as $$ begin end $$;", "CREATE FUNCTION", ""},
		{"control: an UPDATE of a store table", "update project_pauses set ended_at = null where false;", "UPDATE", ""},
		{"control: a read of pg_settings", "select setting from pg_settings where name = 'lock_timeout';", "SELECT", ""},
		{"control: a COPY out of pg_db_role_setting", "copy pg_catalog.pg_db_role_setting to stdout;", "COPY", ""},
		{"control: an INSERT into pg_temp.pg_probe", "insert into pg_temp.pg_probe values (1);", "INSERT", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(tc.sql + "\n"), previous: []string{commitAt(t, "HEAD~1")},
				findings: []string{tc.kind + " sha256:" + fileSum(tc.sql)}, reason: "the probe's audit"})
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.reason == "" {
				if err != nil || !strings.Contains(out.String(), "\naccepted by record: the probe's audit\n") {
					t.Errorf("check = %v with output %q, want the record to accept the statement", err, out.String())
				}
				return
			}
			if want := tc.reason + ", which can change how PostgreSQL reads a CHECK, so no record can accept it: " + tc.sql; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("check = %v, want the refusal %q", err, want)
			}
			if err != nil && strings.Contains(err.Error(), "record finding:") {
				t.Errorf("check = %v, want no record finding", err)
			}
			if strings.Contains(out.String(), "accepted by record") {
				t.Errorf("output = %q, want no refusal accepted", out.String())
			}
		})
	}
}

// TestNoRecordAcceptsAStatementThatAddsAnInheritanceChildOrAPartition runs check on one statement at
// a time under a record of its exact file that lists the statement's finding. The rule for a CHECK on
// an added column reads the default of the table the column is added to, but PostgreSQL also adds the
// CHECK to each inheritance child, and a child that already has a column of that name keeps its own
// default. So a statement that creates an inheritance child or a partition, or makes a table one,
// refuses with no finding, also inside CREATE SCHEMA or CREATE FOREIGN TABLE, and the record accepts
// nothing. A statement that removes a child or a partition, and an ALTER INDEX ATTACH PARTITION, which
// adds no table to a parent, stay refusals the record accepts, and a partitioned table with no
// partition passes with no refusal and no schema change.
func TestNoRecordAcceptsAStatementThatAddsAnInheritanceChildOrAPartition(t *testing.T) {
	for _, tc := range []struct{ name, sql, kind, reason string }{
		{"CREATE TABLE INHERITS", "create table probe_child (x integer default -1) inherits (probe_parent);", "CREATE", "creates public.probe_child as an inheritance child of public.probe_parent"},
		{"CREATE TABLE INHERITS from two parents", "create table probe_child () inherits (probe_parent, store.probe_other);", "CREATE", "creates public.probe_child as an inheritance child of public.probe_parent, store.probe_other"},
		{"CREATE TABLE PARTITION OF", "create table probe_part partition of probe_parent for values in (1);", "CREATE", "creates public.probe_part as a partition of public.probe_parent"},
		{"CREATE FOREIGN TABLE INHERITS", "create foreign table probe_child () inherits (probe_parent) server probe_server;", "CREATE FOREIGN TABLE", "creates public.probe_child as an inheritance child of public.probe_parent"},
		{"CREATE FOREIGN TABLE PARTITION OF", "create foreign table probe_part partition of probe_parent for values in (1) server probe_server;", "CREATE FOREIGN TABLE", "creates public.probe_part as a partition of public.probe_parent"},
		{"CREATE SCHEMA with a table that inherits", "create schema probe create table probe.probe_child () inherits (public.probe_parent);", "CREATE SCHEMA", "creates probe.probe_child as an inheritance child of public.probe_parent"},
		{"ALTER TABLE INHERIT", "alter table probe_child inherit probe_parent;", "ALTER TABLE", "makes public.probe_child an inheritance child of public.probe_parent"},
		{"ALTER TABLE ATTACH PARTITION", "alter table probe_parent attach partition store.probe_part for values in (1);", "ALTER TABLE", "attaches store.probe_part as a partition of public.probe_parent"},
		{"ALTER FOREIGN TABLE INHERIT", "alter foreign table probe_child inherit probe_parent;", "ALTER TABLE", "makes public.probe_child an inheritance child of public.probe_parent"},
		{"control: ALTER INDEX ATTACH PARTITION", "alter index probe_parent_idx attach partition probe_part_idx;", "ALTER TABLE", ""},
		{"control: ALTER TABLE NO INHERIT", "alter table probe_child no inherit probe_parent;", "ALTER TABLE", ""},
		{"control: ALTER TABLE DETACH PARTITION", "alter table probe_parent detach partition probe_part;", "ALTER TABLE", ""},
		{"control: a partitioned table with no partition", "create table probe_parent (id integer) partition by list (id);", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.kind == "" {
				result, err := classifyMigration(tc.sql, "")
				if err != nil || len(result.changes) != 0 {
					t.Errorf("classifyMigration(%q) = %v with %d schema changes, want no refusal and none", tc.sql, err, len(result.changes))
				}
				return
			}
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(tc.sql + "\n"), previous: []string{commitAt(t, "HEAD~1")},
				findings: []string{tc.kind + " sha256:" + fileSum(tc.sql)}, reason: "the probe's audit"})
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.reason == "" {
				if err != nil || !strings.Contains(out.String(), "\naccepted by record: the probe's audit\n") {
					t.Errorf("check = %v with output %q, want the record to accept the statement", err, out.String())
				}
				return
			}
			if want := tc.reason + ", which the rule for a CHECK on an added column assumes no table has, so no record can accept it: " + tc.sql; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("check = %v, want the refusal %q", err, want)
			}
			if err != nil && strings.Contains(err.Error(), "record finding:") {
				t.Errorf("check = %v, want no record finding", err)
			}
			if strings.Contains(out.String(), "accepted by record") {
				t.Errorf("output = %q, want no refusal accepted", out.String())
			}
		})
	}
}

// TestNoRecordAcceptsADefaultChangeOfAColumnWithAnAddedCheck runs check on a candidate whose new
// migrations add a column with a CHECK that its default passes and then change that column's default,
// in the same statement, a later statement or a later migration, under records that list every
// finding the check prints. The evaluator read the CHECK against the default the column was added
// with, so the change refuses with no finding and names the CHECK, and the records accept nothing of
// it. A default change of another column stays a refusal a record accepts.
func TestNoRecordAcceptsADefaultChangeOfAColumnWithAnAddedCheck(t *testing.T) {
	const first = daemon + "/internal/store/migrations/20990101000000_probe_first.up.sql"
	const second = daemon + "/internal/store/migrations/20990101000001_probe_second.up.sql"
	const addColumn = "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);"
	const setDefault = "alter table issues alter column links_seq set default -1;"
	const sameStatement = "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0), alter column links_seq set default -1;"
	const otherColumn = "alter table issues alter column title set default '';"
	changes := func(where, statement string) string {
		return "changes the default of public.issues.links_seq, and the rollback check read the CHECK that " + where + " adds to that column against the default it was added with, so no record can accept it: " + statement
	}
	for _, tc := range []struct {
		name, firstSQL, secondSQL, want string
		findings                        [2][]string
	}{
		{"in the same statement", sameStatement, "", changes("this migration", sameStatement), [2][]string{{"ALTER TABLE sha256:" + fileSum(sameStatement)}}},
		{"in a later statement", addColumn + "\n" + setDefault, "", changes("this migration", setDefault), [2][]string{{"ALTER TABLE sha256:" + fileSum(setDefault)}}},
		{"in a later migration", addColumn, setDefault, changes(first, setDefault), [2][]string{nil, {"ALTER TABLE sha256:" + fileSum(setDefault)}}},
		{"control: of another column", addColumn + "\n" + otherColumn, "", "", [2][]string{{"ALTER TABLE sha256:" + fileSum(otherColumn)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes := []struct {
				version  int
				path     string
				sql      string
				findings []string
			}{{20990101000000, first, tc.firstSQL, tc.findings[0]}, {20990101000001, second, tc.secondSQL, tc.findings[1]}}
			files := map[string]string{}
			var records []acceptedMigration
			for _, m := range probes {
				if m.sql == "" {
					continue
				}
				files[m.path] = m.sql + "\n"
				if m.findings != nil {
					records = append(records, acceptedMigration{version: m.version, path: m.path, fileSHA256: fileSum(m.sql + "\n"),
						findings: m.findings, reason: "the probe's audit of " + filepath.Base(m.path)})
				}
			}
			gitRepository(t, claimsReader, files)
			for i := range records {
				records[i].previous = []string{commitAt(t, "HEAD~1")}
			}
			useRecords(t, records...)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil || !strings.Contains(out.String(), "\naccepted by record: the probe's audit of 20990101000000_probe_first.up.sql\n") {
					t.Errorf("check = %v with output %q, want the record to accept the statement", err, out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "record finding:") {
				t.Errorf("check = %v, want no record finding", err)
			}
			if strings.Contains(out.String(), "accepted by record") {
				t.Errorf("output = %q, want no refusal accepted", out.String())
			}
		})
	}
}

// TestARecordAcceptsACheckOnAnIdentityOrGeneratedColumnByItsStatementsFinding runs check on a
// candidate whose new migration adds an identity or generated column with a CHECK, under a record
// that lists each statement's finding. PostgreSQL fills such a column itself, so the evaluator does
// not read its CHECK, and the statement's own finding covers that: the record's audit states what
// it read of the values PostgreSQL fills in. A SET GENERATED of the column later keeps its sequence,
// and a record accepts it too, by its own finding alone. A RESTART changes the values, a CHECK that
// reads another column stays a refusal of its own, and so does a required generated column, whose
// expression can give NULL, so no record accepts any of these.
// A case's listed is the number of statements, from the first, whose findings the record lists,
// and 0 lists the finding of each statement.
func TestARecordAcceptsACheckOnAnIdentityOrGeneratedColumnByItsStatementsFinding(t *testing.T) {
	const identity = "alter table issues add column links_seq bigint generated by default as identity (minvalue -1 start with 1) check (links_seq >= 0);"
	const restart = "alter table issues alter column links_seq restart with -1;"
	const setGenerated = "alter table issues alter column links_seq set generated always;"
	for _, tc := range []struct {
		name, sql, want string
		listed          int
	}{
		{"identity column", identity, "", 0},
		{"required identity column", "alter table issues add column links_seq bigint not null generated by default as identity check (links_seq >= 0);", "", 0},
		{"stored generated column", "alter table issues add column links_seq bigint generated always as (1) stored check (links_seq >= 0);", "", 0},
		{"identity column whose CHECK is false for NULL, which its sequence never gives", "alter table issues add column links_seq bigint generated by default as identity check (links_seq is not null);", "", 0},
		{"identity column, then SET GENERATED", identity + "\n" + setGenerated, "", 0},
		{"identity column, then SET GENERATED, under a record of the first statement alone", identity + "\n" + setGenerated, "cannot classify migration statement: " + setGenerated, 1},
		{"identity column, then RESTART", identity + "\n" + restart, "changes how PostgreSQL fills public.issues.links_seq in a row whose insert leaves it out, and the CHECK that this migration adds to that column was read for how PostgreSQL filled it when it was added, so no record can accept it: " + restart, 0},
		{"generated column whose CHECK reads another column", "alter table issues add column links_seq bigint generated always as (1) stored check (links_seq >= length(title));", "adds a CHECK constraint to public.issues.links_seq that reads public.issues.title", 0},
		{"required generated column", "alter table issues add column links_seq bigint generated always as (null::bigint) stored not null check (links_seq >= 0);", "adds a required column public.issues.links_seq without a non-null default", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var findings []string
			for i, statement := range strings.Split(tc.sql, "\n") {
				if tc.listed == 0 || i < tc.listed {
					findings = append(findings, "ALTER TABLE sha256:"+fileSum(statement))
				}
			}
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(tc.sql + "\n"), previous: []string{commitAt(t, "HEAD~1")},
				findings: findings, reason: "the probe's audit"})
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil || !strings.Contains(out.String(), "\naccepted by record: the probe's audit\n") {
					t.Errorf("check = %v with output %q, want the record to accept the migration", err, out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
		})
	}
}

// TestARecordAcceptsAColumnOfATypeThatCanBeADomainByItsStatementsFinding runs check on a candidate
// that adds a column of a type the check cannot show is free of domain constraints. PostgreSQL checks
// a column's default against its type when it adds the column, except a domain's constraints, which
// it checks only against the rows the table holds, so the refusal has the statement's finding, which
// a record's audit of the type can accept. A type change of a column the candidate adds stays a
// refusal no record can accept, whatever the column's default.
// A record of the CREATE DOMAIN alone accepts a column of a built-in type name after a domain of
// that name in pg_temp: a type in pg_temp is the only one PostgreSQL finds before pg_catalog's, and
// when the migration's session ends, PostgreSQL drops it with each column of that type, so no
// previous daemon inserts into such a column.
func TestARecordAcceptsAColumnOfATypeThatCanBeADomainByItsStatementsFinding(t *testing.T) {
	const domain = "alter table issues add column links_seq public.positive_int default 0;"
	const narrow = "alter table issues alter column links_seq type varchar(2);"
	const doBlock = "do $$ begin end $$;"
	const mixed = "alter table issues add column ok bigint default 0 check (ok >= 0), add column x public.positive_int;"
	const refused = "alter table issues add column x public.positive_int, enable row level security;"
	const two = "alter table issues add column x positive_int, add column y public.positive_int;"
	const risk = "adds public.issues.x of type public.positive_int, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"
	const builtin = "alter table issues add column x int8;"
	const set = "set local lock_timeout = '1s';"
	const tempDomain = "create domain pg_temp.int8 as bigint check (value > 0);"
	for _, tc := range []struct {
		name, sql string
		findings  []string
		want      string
	}{
		{"a column of a type that can be a domain, with no record", domain, nil,
			"adds public.issues.links_seq of type public.positive_int, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it\nrecord finding: ALTER TABLE sha256:" + fileSum(domain)},
		{"a column of a type that can be a domain, under a record of its finding", domain, []string{"ALTER TABLE sha256:" + fileSum(domain)}, ""},
		{"a type change of a column the candidate adds, which makes its default too long", "alter table issues add column links_seq varchar(5) default 'abc';\n" + narrow, []string{"ALTER TABLE sha256:" + fileSum(narrow)},
			"changes the type of public.issues.links_seq"},
		{"a column of a type that can be a domain beside a CHECK after a refused statement, with no record", doBlock + "\n" + mixed, nil,
			", which can change how PostgreSQL reads the CHECK; the statement also " + risk + "\nrecord finding: ALTER TABLE sha256:" + fileSum(mixed)},
		{"a column of a type that can be a domain beside a CHECK after a refused statement, under a record of both findings", doBlock + "\n" + mixed,
			[]string{"DO sha256:" + fileSum(doBlock), "ALTER TABLE sha256:" + fileSum(mixed)}, ""},
		{"a column of a type that can be a domain in a statement refused for another reason, with no record", refused, nil,
			"cannot classify migration statement; the statement also " + risk + ": " + refused + "\nrecord finding: ALTER TABLE sha256:" + fileSum(refused)},
		{"a column of a type that can be a domain in a statement refused for another reason, under a record of its finding", refused,
			[]string{"ALTER TABLE sha256:" + fileSum(refused)}, ""},
		{"two columns of types that can be domains, with no record", two, nil,
			"adds public.issues.x of type positive_int, public.issues.y of type public.positive_int, and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it\nrecord finding: ALTER TABLE sha256:" + fileSum(two)},
		{"two columns of types that can be domains, under one record of their statement's finding", two, []string{"ALTER TABLE sha256:" + fileSum(two)}, ""},
		{"a column of a built-in type name after a DO block, under a record of the DO alone", doBlock + "\n" + builtin, []string{"DO sha256:" + fileSum(doBlock)}, ""},
		{"a column of a built-in type name after a domain of that name in pg_temp, under a record of the CREATE DOMAIN alone", tempDomain + "\n" + builtin,
			[]string{"CREATE DOMAIN sha256:" + fileSum(tempDomain)}, ""},
		{"a column of a built-in type name after a SET, under a record of the SET alone", set + "\n" + builtin, []string{"SET sha256:" + fileSum(set)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: tc.sql + "\n"})
			if tc.findings != nil {
				useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(tc.sql + "\n"), previous: []string{commitAt(t, "HEAD~1")},
					findings: tc.findings, reason: "the probe's audit"})
			}
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil || !strings.Contains(out.String(), "\naccepted by record: the probe's audit\n") {
					t.Errorf("check = %v with output %q, want the record to accept the migration", err, out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
			if tc.findings != nil && err != nil && strings.Contains(err.Error(), "record finding:") {
				t.Errorf("check = %v, want no record finding", err)
			}
			if strings.Contains(out.String(), "accepted by record") {
				t.Errorf("output = %q, want no refusal accepted", out.String())
			}
		})
	}
}

// TestOnlyAnExplainThatRunsItsStatementShadowsATypeName classifies a CREATE TABLE AS of a temporary
// table text under EXPLAIN, then a CHECK on an added text column. EXPLAIN runs the statement, and so
// creates the table, only with ANALYZE on; a plan-only EXPLAIN creates nothing, so the CHECK takes no
// type-shadow refusal from it.
func TestOnlyAnExplainThatRunsItsStatementShadowsATypeName(t *testing.T) {
	t.Parallel()
	const shadow = "adds a CHECK constraint to public.issues.p whose type text names a relation or type the migration creates"
	for _, tc := range []struct {
		name, explain string
		shadows       bool
	}{
		{"EXPLAIN", "explain", false},
		{"EXPLAIN (ANALYZE false)", "explain (analyze false)", false},
		{"EXPLAIN (ANALYZE off, VERBOSE)", "explain (analyze off, verbose)", false},
		{"EXPLAIN (ANALYZE 0)", "explain (analyze 0)", false},
		{"EXPLAIN ANALYZE", "explain analyze", true},
		{"EXPLAIN (ANALYZE)", "explain (analyze)", true},
		{"EXPLAIN (ANALYZE true)", "explain (analyze true)", true},
		{"EXPLAIN (ANALYZE on)", "explain (analyze on)", true},
		{"EXPLAIN (ANALYZE 1)", "explain (analyze 1)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := tc.explain + " create temp table text as select 1 as n; alter table public.issues add column p text check (p is null);"
			result, err := classifyMigration(sql, "")
			if want := "cannot classify migration statement: " + tc.explain + " create temp table text"; err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("classifyMigration = %v, want the EXPLAIN's own refusal %q", err, want)
			}
			diagnostics := []string{err.Error()}
			for _, change := range result.changes {
				diagnostics = append(diagnostics, change.description())
			}
			if got := strings.Contains(strings.Join(diagnostics, "\n"), shadow); got != tc.shadows {
				t.Errorf("diagnostics = %q, want the type-shadow refusal %t", diagnostics, tc.shadows)
			}
		})
	}
}

// TestTheReplayRunsForACandidateWhoseOnlyNewMigrationIsAnAcceptedCheck runs check on a candidate
// whose one new migration is #18041's statement, which leaves no schema change to check. The static
// check passes, and with -replay the check goes on to the replay, which stops here for want of a
// PostgreSQL server.
func TestTheReplayRunsForACandidateWhoseOnlyNewMigrationIsAnAcceptedCheck(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{recordedProbe: "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);\n"})
	useRecords(t)
	if err := check(io.Discard, "HEAD~1", "HEAD", runStandalone); err != nil {
		t.Fatalf("check = %v, want it to pass", err)
	}
	t.Setenv("LEGION_TEST_PG_DSN", "")
	if err, want := check(io.Discard, "HEAD~1", "HEAD", runWithReplay), "rollback replay requires an isolated PostgreSQL server"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check -replay = %v, want it to reach the replay, which stops with %q", err, want)
	}
}

// replayProvedProbeRecord is a record of the probe in the second form: it lists no previous commit and
// leaves to the PostgreSQL replay the proof that the probe changes nothing in the previous schema.
func replayProvedProbeRecord(sql string) acceptedMigration {
	record := probeRecord(sql)
	record.replayProvesNoSchemaChange = true
	return record
}

// TestARecordThatTheReplayProvesAcceptsItsFindingsAgainstAnyPreviousCommit runs check without -replay
// on a candidate that adds the recorded probe, against two previous commits, under a record that lists
// no previous commit and sets replayProvesNoSchemaChange. Against each, the check prints both findings
// as accepted by the record and refuses with the one refusal that asks for the replay, which names the
// migration and that commit. With -replay, the check has no refusal of its own and goes on to the
// replay. A file with one changed byte still refuses as it does with no record.
func TestARecordThatTheReplayProvesAcceptsItsFindingsAgainstAnyPreviousCommit(t *testing.T) {
	gitRepository(t, claimsReader, nil, map[string]string{recordedProbe: probeSQL})
	useRecords(t, replayProvedProbeRecord(probeSQL))
	for _, previous := range []string{"HEAD~2", "HEAD~1"} {
		var out strings.Builder
		err := check(&out, previous, "HEAD", runStandalone)
		want := "record 20990101000000 requires PostgreSQL replay to prove that migration " + recordedProbe +
			" changes nothing in the schema of previous release " + commitAt(t, previous)
		if err == nil || err.Error() != want {
			t.Errorf("check against %s = %v, want only the refusal %q", previous, err, want)
		}
		for _, accepted := range acceptedProbeRefusals {
			if !accepted.MatchString(out.String()) {
				t.Errorf("output against %s = %q, want a match for %q", previous, out.String(), accepted)
			}
		}
	}
	t.Setenv("LEGION_TEST_PG_DSN", "")
	if err, want := check(io.Discard, "HEAD~2", "HEAD", runWithReplay), "rollback replay requires an isolated PostgreSQL server in LEGION_TEST_PG_DSN"; err == nil || err.Error() != want {
		t.Errorf("check -replay = %v, want only the replay's own refusal %q", err, want)
	}

	changed := strings.Replace(probeSQL, ";\n", "; ", 1)
	gitRepository(t, claimsReader, map[string]string{recordedProbe: changed})
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", runStandalone)
	assertProbeRefused(t, out.String(), err)
	if err != nil && strings.Contains(err.Error(), "requires PostgreSQL replay to prove") {
		t.Errorf("check of a changed file = %v, want no refusal that asks for the replay: the record does not match", err)
	}
}

// TestARecordWithBothFormsOrNeitherIsRefused runs check and the records check under a record that
// lists previous commits and also sets replayProvesNoSchemaChange, and under one that does neither. A
// record takes exactly one of the two forms, so each such record accepts nothing and fails both checks.
func TestARecordWithBothFormsOrNeitherIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record func(previous string) acceptedMigration
		want   string
	}{
		{"both forms", func(previous string) acceptedMigration {
			record := probeRecord(probeSQL, previous)
			record.replayProvesNoSchemaChange = true
			return record
		}, "record 20990101000000 of " + recordedProbe + " lists previous commits and also sets replayProvesNoSchemaChange: a record takes exactly one of the two forms"},
		{"neither form", func(string) acceptedMigration { return probeRecord(probeSQL) },
			"record 20990101000000 of " + recordedProbe + " lists no previous commit and does not set replayProvesNoSchemaChange: a record takes exactly one of the two forms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL})
			useRecords(t, tc.record(commitAt(t, "HEAD~1")))
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
			assertProbeRefused(t, out.String(), err)
			for _, release := range []bool{false, true} {
				if err := checkRecords(io.Discard, "HEAD", release); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("checkRecords with release %t = %v, want the refusal %q", release, err, tc.want)
				}
			}
		})
	}
}

// TestAStaticRunLeavesEachRecordProofToTheReplay runs finishWithoutReplay with a record proof, which
// only the replay can make, and runs check without the replay on a candidate that adds the task fence
// migration under the shipped record. A standalone run refuses the proof. A static run lists it as left
// to the replay, which must pass, and refuses only what it found itself.
func TestAStaticRunLeavesEachRecordProofToTheReplay(t *testing.T) {
	proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(probeSQL), Previous: unnamedRelease, path: recordedProbe}
	unproved := "record 20990101000000 requires PostgreSQL replay to prove that migration " + recordedProbe +
		" changes nothing in the schema of previous release " + unnamedRelease
	refused := errors.New("migration n.up.sql: adds a CHECK constraint to public.issues")
	for _, tc := range []struct {
		name     string
		problems []error
		run      runKind
		wantErr  []string
		wantOut  []string
	}{
		{"standalone run refuses the proof", []error{nil}, runStandalone, []string{unproved}, nil},
		{"standalone run refuses both", []error{refused}, runStandalone, []string{refused.Error(), unproved}, nil},
		{"static run passes and lists the proof", []error{nil}, runStatic, nil,
			[]string{"Left to the replay, which must pass: 1 record proofs", "needs the replay: " + unproved}},
		{"static run refuses only its own finding", []error{refused}, runStatic, []string{refused.Error()},
			[]string{"Left to the replay, which must pass: 1 record proofs", "needs the replay: " + unproved}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := finishWithoutReplay(&out, tc.problems, nil, []recordProof{proof}, tc.run)
			var gotErr []string
			if err != nil {
				gotErr = strings.Split(err.Error(), "\n")
			}
			if !reflect.DeepEqual(gotErr, tc.wantErr) {
				t.Errorf("refusals = %q, want %q", gotErr, tc.wantErr)
			}
			var gotOut []string
			if text := strings.TrimSuffix(out.String(), "\n"); text != "" {
				gotOut = strings.Split(text, "\n")
			}
			if !reflect.DeepEqual(gotOut, tc.wantOut) {
				t.Errorf("output = %q, want %q", gotOut, tc.wantOut)
			}
		})
	}
	t.Run("the shipped task fence record", func(t *testing.T) {
		record := shippedTaskFenceRecord(t)
		gitRepository(t, claimsReader, map[string]string{taskFencePath: taskFenceSQL})
		useRecords(t, record)
		need := fmt.Sprintf("record %d requires PostgreSQL replay to prove that migration %s changes nothing in the schema of previous release %s",
			record.version, taskFencePath, commitAt(t, "HEAD~1"))
		if err := check(io.Discard, "HEAD~1", "HEAD", runStandalone); err == nil || err.Error() != need {
			t.Errorf("check = %v, want only the refusal %q", err, need)
		}
		var out strings.Builder
		if err := check(&out, "HEAD~1", "HEAD", runStatic); err != nil {
			t.Errorf("check --static = %v, want a pass that leaves the record proof to the replay", err)
		}
		if want := "\nLeft to the replay, which must pass: 1 record proofs\nneeds the replay: " + need + "\n"; !strings.Contains(out.String(), want) {
			t.Errorf("check --static output = %q, want %q", out.String(), want)
		}
	})
}

// TestTheReplayRequiresTheRecordProofOfEachCandidateMigratedTemplate reads candidate-migrated runs in
// which each package's template printed testdb's migrated-template line, and the applier printed the
// record's proof line for some of them. The replay passes only when each template proved the record
// against the previous release of the check, and says so; it refuses a run with a template that
// printed no proof, with a proof against another previous release, or with no template at all. The
// proof line is the applier's, not a line of the test that printed it.
func TestTheReplayRequiresTheRecordProofOfEachCandidateMigratedTemplate(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	const other = "89abcdef0123456789abcdef0123456789abcdef"
	proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(probeSQL), Previous: unnamedRelease}
	proved := func(commit string) string {
		return "record 20990101000000: its migration changed nothing in the schema of previous release " + commit + " (42 objects read, 7 kinds counted)"
	}
	event := func(pkg, name, action, output string) string {
		line, err := json.Marshal(map[string]string{"Package": pkg, "Test": name, "Action": action, "Output": output})
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n"
	}
	run := func(proofs map[string]string, templates bool) string {
		var stream strings.Builder
		for _, pkg := range []string{store, record} {
			if line := proofs[pkg]; line != "" {
				stream.WriteString(event(pkg, "TestOldRead", "output", line+"\n"))
			}
			if templates {
				stream.WriteString(event(pkg, "TestOldRead", "output", "testdb: migrated template legion_"+pkg[strings.LastIndexByte(pkg, '/')+1:]+"_test in 1.2s\n"))
			}
			stream.WriteString(event(pkg, "TestOldRead", "output", replayCloneLine+"\n"))
			stream.WriteString(event(pkg, "TestOldRead", "pass", ""))
			stream.WriteString(event(pkg, "", "pass", ""))
		}
		return stream.String()
	}
	refusal := func(proved, templates int) string {
		return fmt.Sprintf("record 20990101000000: the replay proved on %d of %d candidate-migrated templates that migration %s changes nothing in the schema of previous release %s",
			proved, templates, filepath.Base(recordedProbe), unnamedRelease)
	}
	for _, tc := range []struct {
		name      string
		proofs    map[string]string
		templates bool
		want      string
	}{
		{"each template proved the record", map[string]string{store: proved(unnamedRelease), record: proved(unnamedRelease)}, true, ""},
		{"one template printed no proof", map[string]string{store: proved(unnamedRelease)}, true, refusal(1, 2)},
		{"one proof names another previous release", map[string]string{store: proved(unnamedRelease), record: proved(other)}, true, refusal(1, 2)},
		{"no template", nil, false, refusal(0, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			suite, err := readReplayOutput(io.Discard, strings.NewReader(run(tc.proofs, tc.templates)))
			if err != nil {
				t.Fatal(err)
			}
			for key, test := range suite.cases {
				for _, line := range test.lines {
					if strings.HasPrefix(line, "record 20990101000000: ") {
						t.Errorf("%s holds the applier's proof line %q as a line of its own", key, line)
					}
				}
			}
			var out strings.Builder
			err = suite.proved(&out, []recordProof{proof})
			if tc.want == "" {
				want := "record 20990101000000: each of 2 candidate-migrated templates proved that migration " + filepath.Base(recordedProbe) +
					" changes nothing in the schema of previous release " + unnamedRelease + "\n"
				if err != nil || out.String() != want {
					t.Errorf("proved = %v with output %q, want nil and %q", err, out.String(), want)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Errorf("proved = %v, want %q", err, tc.want)
			}
		})
	}
}

// unnamedRelease stands for the commit of a previous release that no record names.
const unnamedRelease = "0123456789abcdef0123456789abcdef01234567"

const taskFenceVersion = 20270102020259

func shippedTaskFenceRecord(t *testing.T) acceptedMigration {
	t.Helper()
	i := slices.IndexFunc(acceptedMigrations, func(r acceptedMigration) bool { return r.version == taskFenceVersion })
	if i < 0 {
		t.Fatal("no compiled-in record of 20270102020259_task_fence_triggers")
	}
	return acceptedMigrations[i]
}

func proofAgainstUnnamedRelease(record acceptedMigration) recordProof {
	return recordProof{Version: record.version, Migration: filepath.Base(record.path), FileSHA256: record.fileSHA256, Previous: unnamedRelease}
}

// previousReleaseDatabase creates a database at the schema of a release that the task fence migration
// is new to, with the 12 fence triggers and legion_tree_fence: each migration this commit embeds below
// 20270102020259, applied as the replay's applier applies migrations. Then it runs each of extra.
func previousReleaseDatabase(t *testing.T, extra ...string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	below := slices.DeleteFunc(all, func(m migrations.Migration) bool { return m.Version >= taskFenceVersion })
	dsn := testdb.PlainDatabase(t, "rollback_check_previous")
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Migrate(ctx, below); err != nil {
		t.Fatal(err)
	}
	execAll(t, dsn, extra...)
	return dsn
}

func execAll(t *testing.T, dsn string, statements ...string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, sql := range statements {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

func queryText(t *testing.T, dsn, sql string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var text string
	if err := conn.QueryRow(ctx, sql).Scan(&text); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return text
}

// candidateMigrations writes, as replayMigrations writes the candidate's, each migration this commit
// embeds up to version and each file of extra into a directory, with no index check and the record
// proofs.
func candidateMigrations(t *testing.T, version int, extra map[string]string, proofs ...recordProof) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := maps.Clone(extra)
	if files == nil {
		files = map[string]string{}
	}
	for _, m := range all {
		if m.Version <= version {
			files[m.Name] = m.SQL
		}
	}
	manifest, err := json.Marshal(append([]recordProof{}, proofs...))
	if err != nil {
		t.Fatal(err)
	}
	files[replayIndexManifest] = "[]"
	files[replayRecordManifest] = string(manifest)
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestTheReplayProvesTheShippedTaskFenceRecordOnAPreviousReleaseThatHasItsTriggers runs the replay's
// applier, as the previous release's test template calls it, on a database at the schema of a release
// that no record names and that has the 12 fence triggers and legion_tree_fence. The candidate adds the
// task fence migration and one more migration, which makes a table. The applier applies the task fence
// migration alone, finds the schema unchanged and prints that for the record and the previous release;
// then it applies both candidate migrations.
func TestTheReplayProvesTheShippedTaskFenceRecordOnAPreviousReleaseThatHasItsTriggers(t *testing.T) {
	record := shippedTaskFenceRecord(t)
	dsn := previousReleaseDatabase(t)
	dir := candidateMigrations(t, record.version, map[string]string{"20990101000000_probe_note.up.sql": "create table probe_note (note text);\n"},
		proofAgainstUnnamedRelease(record))
	t.Setenv(replayDSN, dsn)
	t.Setenv("LEGION_ROLLBACK_EXPECTED", "2")
	var out strings.Builder
	if err := applyReplayMigrations(context.Background(), &out, dir); err != nil {
		t.Fatalf("applyReplayMigrations = %v, want the record proved and both migrations applied", err)
	}
	want := regexp.MustCompile(`\Arecord 20270102020259: its migration changed nothing in the schema of previous release ` + unnamedRelease +
		` \([1-9][0-9]* objects read, [1-9][0-9]* kinds counted\)\n` + regexp.QuoteMeta(replayMarker) + `2\n\z`)
	if !want.MatchString(out.String()) {
		t.Errorf("output = %q, want a match for %q", out.String(), want)
	}
	if got := queryText(t, dsn, "select count(*)::text from schema_version where version in (20270102020259, 20990101000000)"); got != "2" {
		t.Errorf("recorded candidate versions = %s, want 2", got)
	}
}

// TestTheReplayRefusesTheShippedTaskFenceRecordOnAPreviousReleaseThatLacksATrigger runs the applier on
// a database at the schema of a previous release without one of the 12 fence triggers, as a release
// whose way back dropped it would be. The task fence migration would make that trigger again, so the
// applier refuses the record, names the previous release and that trigger alone, and applies no
// migration: the trigger is still missing and the version unrecorded.
func TestTheReplayRefusesTheShippedTaskFenceRecordOnAPreviousReleaseThatLacksATrigger(t *testing.T) {
	record := shippedTaskFenceRecord(t)
	dsn := previousReleaseDatabase(t, "drop trigger task_take_requests_tree_fence on task_take_requests")
	dir := candidateMigrations(t, record.version, nil, proofAgainstUnnamedRelease(record))
	t.Setenv(replayDSN, dsn)
	t.Setenv("LEGION_ROLLBACK_EXPECTED", "1")
	var out strings.Builder
	err := applyReplayMigrations(context.Background(), &out, dir)
	counted := func(name, count string) string {
		return queryText(t, dsn, "select format('  changed count "+name+" from %s to %s', n, n + 1) from ("+count+") c(n)")
	}
	want := "record 20270102020259 does not accept migration 20270102020259_task_fence_triggers.up.sql: it changed the schema of previous release " +
		unnamedRelease + ":\n" +
		"  added dependency trigger task_take_requests_tree_fence on table public.task_take_requests depends on function public.legion_tree_fence()\n" +
		"  added dependency trigger task_take_requests_tree_fence on table public.task_take_requests depends on table public.task_take_requests\n" +
		"  added trigger public.task_take_requests.task_take_requests_tree_fence\n" +
		counted("pg_depend deptype a", "select count(*) from pg_depend where deptype = 'a'") + "\n" +
		counted("pg_depend deptype n", "select count(*) from pg_depend where deptype = 'n'") + "\n" +
		counted("pg_trigger", "select count(*) from pg_trigger")
	if err == nil || err.Error() != want {
		t.Errorf("applyReplayMigrations = %v, want %q", err, want)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none: no proof and no migration", out.String())
	}
	if got := queryText(t, dsn, "select count(*)::text from pg_trigger where tgname = 'task_take_requests_tree_fence'"); got != "0" {
		t.Errorf("task_take_requests_tree_fence triggers after the refusal = %s, want 0", got)
	}
	if got := queryText(t, dsn, "select count(*)::text from schema_version where version = 20270102020259"); got != "0" {
		t.Errorf("recorded 20270102020259 after the refusal = %s, want 0", got)
	}
}

const fenceFixture = `create function legion_tree_fence() returns trigger language plpgsql as $$ begin return null; end $$;
create table probe (issue text);
create trigger probe_tree_fence after insert or update or delete on probe for each row execute function legion_tree_fence('issue', 'issue');
`

// makeMissingFence makes the fence trigger of fenceFixture where it is missing, as the task fence
// migration does for its 12 triggers.
const makeMissingFence = `do $$
begin
  if not exists (select from pg_trigger where tgrelid = 'probe'::regclass and tgname = 'probe_tree_fence') then
    create trigger probe_tree_fence after insert or update or delete on probe for each row execute function legion_tree_fence('issue', 'issue');
  end if;
end $$;
`

// TestTheRecordProofNamesEachObjectAMigrationChanges runs the replay's record proof on a database with
// a fence function and a table it fences, once for each probe migration. A DO block that makes only a
// missing trigger, where none is missing, changes nothing, and the proof says so. One that also
// replaces the fence function's body, with each trigger left as it was, or also creates an unrelated
// table or function, changes the schema: the proof refuses and names the previous release and each
// object it changed. Each proof rolls back, so the next reads the same schema.
func TestTheRecordProofNamesEachObjectAMigrationChanges(t *testing.T) {
	t.Parallel()
	dsn := testdb.PlainDatabase(t, "rollback_check_proof")
	execAll(t, dsn, fenceFixture)
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	body := func() string {
		return queryText(t, dsn, "select prosrc from pg_proc where proname = 'legion_tree_fence'")
	}
	original := body()
	for _, tc := range []struct{ name, sql, want string }{
		{"a DO block that makes only a missing trigger", makeMissingFence, ""},
		{"a DO block that also replaces the fence function's body", makeMissingFence + `do $$
begin
  execute 'create or replace function legion_tree_fence() returns trigger language plpgsql as $f$ begin raise exception ''fenced''; end $f$';
end $$;
`, "  changed function public.legion_tree_fence()"},
		{"a DO block that also creates an unrelated table", makeMissingFence + "do $$ begin create table probe_extra (note text); end $$;\n",
			"  added relation public.probe_extra"},
		{"a DO block that also creates an unrelated function", makeMissingFence + "do $$ begin create function probe_extra() returns integer language sql as 'select 1'; end $$;\n",
			"  added function public.probe_extra()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(tc.sql), Previous: unnamedRelease}
			var out strings.Builder
			err := proveRecord(ctx, &out, pool, proof, tc.sql)
			if tc.want == "" {
				want := "record 20990101000000: its migration changed nothing in the schema of previous release " + unnamedRelease + " ("
				if err != nil || !strings.HasPrefix(out.String(), want) {
					t.Errorf("proveRecord = %v with output %q, want nil and %q", err, out.String(), want)
				}
			} else {
				prefix := "record 20990101000000 does not accept migration " + filepath.Base(recordedProbe) + ": it changed the schema of previous release " + unnamedRelease + ":\n"
				if err == nil || !strings.HasPrefix(err.Error(), prefix) || !slices.Contains(strings.Split(err.Error(), "\n"), tc.want) {
					t.Errorf("proveRecord = %v, want %q and the line %q", err, prefix, tc.want)
				}
				if err != nil && strings.Contains(err.Error(), "trigger") {
					t.Errorf("proveRecord = %v, want no trigger named: each stays as it was", err)
				}
				if out.Len() != 0 {
					t.Errorf("output = %q, want none", out.String())
				}
			}
			if got := body(); got != original {
				t.Errorf("legion_tree_fence body after the proof = %q, want %q: the proof rolls back", got, original)
			}
			if got := queryText(t, dsn, "select count(*)::text from pg_class where relname = 'probe_extra'"); got != "0" {
				t.Errorf("probe_extra relations after the proof = %s, want 0", got)
			}
			if got := queryText(t, dsn, "select count(*)::text from pg_proc where proname = 'probe_extra'"); got != "0" {
				t.Errorf("probe_extra functions after the proof = %s, want 0", got)
			}
		})
	}
}

// gapFixture is fenceFixture with a second column, a sequence, a text search configuration, an
// aggregate, a partitioned table whose index has an attached partition and another index, a
// subscription that connects to nothing, and a temporary schema that a closed session left, which the
// probes of TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade change.
const gapFixture = fenceFixture + `alter table probe add column a integer;
create sequence probe_seq;
create text search configuration probe_cfg (copy = pg_catalog.english);
create aggregate probe_agg(integer) (sfunc = int4larger, stype = integer);
create table probe_part (a integer) partition by range (a);
create table probe_part_2 partition of probe_part for values from (10) to (20);
create index probe_part_i on only probe_part (a);
create index probe_part_other_i on only probe_part (a);
create index probe_part_2_i on probe_part_2 (a);
alter index probe_part_i attach partition probe_part_2_i;
create subscription probe_sub connection 'host=/nonexistent dbname=nonexistent' publication probe_pub with (connect = false, slot_name = none);
create temporary table probe_temp (a integer);
`

// absentOID is an OID that no object has: PostgreSQL hands out OIDs from 16384 up, and would have to hand
// out more than four billion to reach it.
const absentOID = "4294967295"

// TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade runs the record proof on a database
// with gapFixture, once for each probe migration. Each probe changes what an earlier proof did not read.
// The independent tester's probe of 79089f80 found the first 14: an object in information_schema or
// pg_catalog, a built-in function's cost or privileges, a language's privileges, the database's
// privileges, a setting of a role in every database, a role, a sequence's owning column, a column's
// statistics target, a table's TOAST options, or the comment on a built-in schema. Its probe of d048f732
// found the next: a built-in aggregate's definition, in pg_aggregate; a mapping of a built-in or the
// database's text search configuration; an aggregate's parallel safety, a column of pg_proc; and a large
// object. Its probe of 10dbfb9e found the parent of an attached index partition, in pg_inherits; a
// security label on a subscription of the database; and a shared dependency of the database or of one
// of its subscriptions. The others are of the same kinds: a comment on such a subscription in
// pg_shdescription, the privileges of a temporary schema, and a row of pg_sequence,
// pg_partitioned_table or pg_attribute that belongs to no object, which only its count shows. Its probe
// of f6d426cd found rows of shared catalogs whose database or subscription does not exist: a shared
// dependency of such a subscription or database, a comment on such a subscription, and a setting of and
// a security label on such a database. The others are of the same kind: a subscription of a database
// that does not exist, with a comment on it; a shared dependency of a tablespace on a role that does not
// exist; and a role membership, a privilege on a parameter, and an owner of the database or of a
// tablespace, where the role does not exist. Its probe of 578cbaa7 found a shared dependency of another
// database whose object is a database, subscription, tablespace or role that does not exist (G1 to G4);
// the same row of this database (G5) and of a shared object (G6) the proof saw, and must still see. So
// sharedCells names each cell of the references that the shared catalogs' rows hold, and
// sharedCellProbes writes a row into each cell that the proof counts or reads; each must change that
// cell's count, or add the line of the read that it names. The proof named before a dependency of no
// object, in pg_depend, which it reads whole.
// PostgreSQL 18 writes pg_init_privs only at initdb, in an extension's script and in a binary upgrade;
// SECURITY LABEL needs a label provider, which the test server loads none of; and only PostgreSQL
// writes the rest; so those probes write the catalog row, as a superuser's migration can. The proof
// refuses each and names the object or the count. A row of data, a DO block that makes only a missing
// trigger, and a temporary table that the migration makes and drops change nothing, and the proof
// passes. Each proof rolls back, so each probe's change is gone after it.
func TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade(t *testing.T) {
	t.Parallel()
	dsn := testdb.PlainDatabase(t, "rollback_check_gaps")
	// PostgreSQL drops no database that has a subscription, so this runs before testdb drops it.
	t.Cleanup(func() { execAll(t, dsn, "drop subscription if exists probe_sub") })
	execAll(t, dsn, gapFixture)
	if got := queryText(t, dsn, "select rolsuper::text from pg_roles where rolname = current_user"); got != "true" {
		t.Fatalf("the test role is a superuser = %s, want true: only a superuser can make most of these changes, as the release replay's role can", got)
	}
	verb := func(count string) string {
		if queryText(t, dsn, count) == "0" {
			return "added"
		}
		return "changed"
	}
	roleSetting := verb("select count(*)::text from pg_db_role_setting where setdatabase = 0 and setrole = (select oid from pg_roles where rolname = current_user)")
	publicComment := verb("select count(*)::text from pg_description where classoid = 'pg_namespace'::regclass and objoid = 'public'::regnamespace")
	database := queryText(t, dsn, "select format('%I', current_database())")
	user := queryText(t, dsn, "select format('%I', current_user)")
	const me = "(select oid from pg_roles where rolname = current_user)"
	databaseObject := queryText(t, dsn, "select pg_describe_object('pg_database'::regclass, oid, 0) from pg_database where datname = current_database()")
	userObject := queryText(t, dsn, "select pg_describe_object('pg_authid'::regclass, oid, 0) from pg_roles where rolname = current_user")
	databaseDependency := verb("select count(*)::text from pg_shdepend where dbid = 0 and classid = 'pg_database'::regclass and objid = (select oid from pg_database where datname = current_database()) and refobjid = " + me)
	subscriptionDependency := verb("select count(*)::text from pg_shdepend where dbid = 0 and classid = 'pg_subscription'::regclass and objid = (select oid from pg_subscription where subname = 'probe_sub') and refobjid = " + me)
	tempSchema := queryText(t, dsn, "select format('%I', min(nspname)) from pg_namespace where nspname ~ '^pg_temp_' and nspowner = 10 and nspacl is null")
	if got := queryText(t, dsn, "select count(*)::text from (select oid from pg_database union all select oid from pg_subscription union all select oid from pg_roles union all select oid from pg_tablespace union all select oid from pg_class) o where o.oid = "+absentOID); got != "0" {
		t.Fatalf("objects with OID %s = %s, want 0: the probes of objects that do not exist use that OID", absentOID, got)
	}
	count := func(name, rows string) string {
		return queryText(t, dsn, "select format('  changed count "+name+" from %s to %s', n, n + 1) from (select count(*) from "+rows+") c(n)")
	}
	orphanSubscription := subscriptionProbe(`'subdbid', ` + absentOID)
	const state = `select row((select count(*) from pg_roles where rolname = 'probe_gap_role'),
  (select count(*) from pg_proc where proname = 'probe_gap'), (select count(*) from pg_class where relname = 'probe_gap'),
  (select count(*) from pg_trigger where tgname = 'probe_gap'),
  (select procost from pg_proc where oid = 'pg_catalog.lpad(text, integer)'::regprocedure),
  (select proacl from pg_proc where oid = 'pg_catalog.pg_sleep(double precision)'::regprocedure),
  (select lanacl from pg_language where lanname = 'plpgsql'), (select datacl from pg_database where datname = current_database()),
  (select count(*) from pg_db_role_setting where setdatabase = 0), (select obj_description('public'::regnamespace, 'pg_namespace')),
  (select count(*) from pg_depend where classid = 'pg_class'::regclass and objid = 'probe_seq'::regclass and deptype = 'a'),
  (select attstattarget from pg_attribute where attrelid = 'probe'::regclass and attname = 'a'),
  (select reloptions from pg_class where oid = (select reltoastrelid from pg_class where oid = 'probe'::regclass)),
  (select aggtransfn::text from pg_aggregate where aggfnoid = 'pg_catalog.max(integer)'::regprocedure),
  (select string_agg(mapdict::regdictionary::text, ',' order by mapcfg, mapseqno) from pg_ts_config_map
    where maptokentype = 1 and mapcfg in ('pg_catalog.english'::regconfig, 'probe_cfg'::regconfig)),
  (select proparallel from pg_proc where oid = 'probe_agg(integer)'::regprocedure), (select count(*) from pg_largeobject_metadata),
  (select initprivs from pg_init_privs where classoid = 'pg_proc'::regclass and objoid = 'pg_catalog.pg_read_file(text)'::regprocedure),
  (select count(*) from pg_seclabel), (select count(*) from pg_shseclabel),
  (select inhparent::regclass::text from pg_inherits where inhrelid = 'probe_part_2_i'::regclass),
  (select count(*) from pg_shdescription), (select count(*) from pg_shdepend),
  (select string_agg(coalesce(nspacl::text, '-'), ',' order by nspname) from pg_namespace where nspname ~ '^pg_temp_'),
  (select count(*) from pg_sequence), (select count(*) from pg_partitioned_table), (select count(*) from pg_attribute where attnum < 0),
  (select count(*) from pg_depend where objid = ` + absentOID + `),
  (select count(*) from pg_shdepend where ` + absentOID + ` in (dbid, classid, objid, refclassid, refobjid)),
  (select count(*) from pg_db_role_setting where ` + absentOID + ` in (setdatabase, setrole)),
  (select count(*) from pg_subscription where oid = ` + absentOID + `), (select count(*) from pg_auth_members where oid = ` + absentOID + `),
  (select row(datdba, dattablespace) from pg_database where datname = current_database()), (select count(*) from pg_parameter_acl where oid = ` + absentOID + `),
  (select count(*) from pg_tablespace where oid = ` + absentOID + `),
  (select count(*) from probe))::text`
	original := queryText(t, dsn, state)
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	cellCount := func(cell string) string {
		return "  changed count " + strings.TrimPrefix(sharedCells[cell], "counted by ") + " from 0 to 1"
	}
	const otherDependency = "pg_shdepend (classid, objid) where dbid is another database and classid is a shared catalog"
	cases := []struct{ name, sql, want string }{
		{"a row of data", "insert into probe (issue, a) values ('LEGION-1', 1);\n", ""},
		{"a DO block that makes only a missing trigger", makeMissingFence, ""},
		{"a temporary table that the migration makes and drops", "create temporary table probe_gap (a integer);\ndrop table probe_gap;\n", ""},
		{"a trigger on an information_schema table", "create trigger probe_gap after insert on information_schema.sql_features for each row execute function public.legion_tree_fence();\n",
			"  added trigger information_schema.sql_features.probe_gap"},
		{"a function in information_schema", "create function information_schema.probe_gap() returns integer language sql as 'select 1';\n",
			"  added function information_schema.probe_gap()"},
		{"a table in information_schema", "create table information_schema.probe_gap (a integer);\n", "  added relation information_schema.probe_gap"},
		{"a function in pg_catalog", "create function pg_catalog.probe_gap() returns integer language sql as 'select 1';\n", "  added function pg_catalog.probe_gap()"},
		{"the cost of a built-in function", "alter function pg_catalog.lpad(text, integer) cost 7;\n", "  changed function pg_catalog.lpad(text, integer)"},
		{"the privileges of a built-in function", "revoke execute on function pg_catalog.pg_sleep(double precision) from public;\n",
			"  changed function pg_catalog.pg_sleep(double precision)"},
		{"the privileges of a built-in language", "revoke usage on language plpgsql from public;\n", "  changed language plpgsql"},
		{"the privileges of the database", "do $$ begin execute format('grant create on database %I to public', current_database()); end $$;\n",
			"  changed database " + database},
		{"a setting of a role in every database", "do $$ begin execute format('alter role %I set work_mem = %L', current_user, '8MB'); end $$;\n",
			"  " + roleSetting + " role setting for role " + user + " in every database"},
		{"a role", "create role probe_gap_role;\n", "  added role probe_gap_role"},
		{"the owning column of a sequence", "alter sequence probe_seq owned by probe.a;\n", "  changed relation public.probe_seq"},
		{"the statistics target of a column", "alter table probe alter column a set statistics 50;\n", "  changed column public.probe.a"},
		{"the options of a table's TOAST table", "alter table probe set (toast.autovacuum_enabled = false);\n", "  changed relation public.probe"},
		{"the comment on a built-in schema", "comment on schema public is 'probe';\n", "  " + publicComment + " comment on schema public"},
		{"the definition of a built-in aggregate", "create or replace aggregate pg_catalog.max(integer) (sfunc = pg_catalog.int4smaller, stype = integer, combinefunc = pg_catalog.int4smaller, sortop = operator(pg_catalog.<), parallel = safe);\n",
			"  changed function pg_catalog.max(integer)"},
		{"a mapping of a built-in text search configuration", "alter text search configuration pg_catalog.english alter mapping for asciiword with simple;\n",
			"  changed text search mapping english token type 1 entry 1"},
		{"a mapping of a text search configuration the database made", "alter text search configuration probe_cfg alter mapping for asciiword with simple;\n",
			"  changed text search mapping public.probe_cfg token type 1 entry 1"},
		{"the parallel safety of an aggregate the database made", "create or replace aggregate probe_agg(integer) (sfunc = int4larger, stype = integer, parallel = safe);\n",
			"  changed function public.probe_agg(integer)"},
		{"a large object", "select pg_catalog.lo_create(424242);\n", "  added large object 424242"},
		{"the initial privileges of a built-in function", "update pg_catalog.pg_init_privs set initprivs = '{}' where classoid = 'pg_proc'::regclass and objoid = 'pg_catalog.pg_read_file(text)'::regprocedure;\n",
			"  changed initial privileges on function pg_read_file(text)"},
		{"a security label", "insert into pg_catalog.pg_seclabel values ('probe'::regclass, 'pg_class'::regclass, 0, 'probe_provider', 'probe');\n",
			"  added security label on table public.probe for provider probe_provider"},
		{"a security label on the database", "insert into pg_catalog.pg_shseclabel select oid, 'pg_database'::regclass, 'probe_provider', 'probe' from pg_database where datname = current_database();\n",
			"  added security label on database " + database + " for provider probe_provider"},
		{"the parent of an attached index partition", "update pg_catalog.pg_inherits set inhparent = 'public.probe_part_other_i'::regclass where inhrelid = 'public.probe_part_2_i'::regclass;\n",
			"  changed index public.probe_part_2_i"},
		{"a security label on a subscription of the database", "insert into pg_catalog.pg_shseclabel select s.oid, 'pg_subscription'::regclass, 'probe_provider', 'probe' from pg_subscription s where s.subname = 'probe_sub';\n",
			"  added security label on subscription probe_sub for provider probe_provider"},
		{"a comment in pg_shdescription on a subscription of the database", "insert into pg_catalog.pg_shdescription select s.oid, 'pg_subscription'::regclass, 'probe' from pg_subscription s where s.subname = 'probe_sub';\n",
			"  added comment on subscription probe_sub"},
		{"a shared dependency of the database", "insert into pg_catalog.pg_shdepend select 0, 'pg_database'::regclass, d.oid, 0, 'pg_authid'::regclass, " + me + ", 'a' from pg_database d where d.datname = current_database();\n",
			"  " + databaseDependency + " shared dependency " + databaseObject + " depends on " + userObject},
		{"a shared dependency of a subscription of the database", "insert into pg_catalog.pg_shdepend select 0, 'pg_subscription'::regclass, s.oid, 0, 'pg_authid'::regclass, " + me + ", 'o' from pg_subscription s where s.subname = 'probe_sub';\n",
			"  " + subscriptionDependency + " shared dependency subscription probe_sub depends on " + userObject},
		{"the privileges of a temporary schema", "grant usage on schema " + tempSchema + " to public;\n", "  added schema " + tempSchema},
		{"a row of pg_sequence of no sequence", `insert into pg_catalog.pg_sequence select (jsonb_populate_record(s, '{"seqrelid": 1}')).* from pg_catalog.pg_sequence s where s.seqrelid = 'probe_seq'::regclass;` + "\n",
			count("pg_sequence", "pg_sequence")},
		{"a row of pg_partitioned_table of no table", `insert into pg_catalog.pg_partitioned_table select (jsonb_populate_record(p, '{"partrelid": 1}')).* from pg_catalog.pg_partitioned_table p where p.partrelid = 'probe_part'::regclass;` + "\n",
			count("pg_partitioned_table", "pg_partitioned_table")},
		{"a system column of no relation", `insert into pg_catalog.pg_attribute select (jsonb_populate_record(a, '{"attrelid": 1}')).* from pg_catalog.pg_attribute a where a.attrelid = 'probe'::regclass and a.attnum = -1;` + "\n",
			count("pg_attribute system", "pg_attribute where attnum < 0")},
		{"a dependency of no object, which the proof reads in pg_depend", "insert into pg_catalog.pg_depend values ('pg_class'::regclass, " + absentOID + ", 0, 'pg_class'::regclass, 'public.probe'::regclass, 0, 'n');\n",
			"  added dependency 1259/" + absentOID + "/0 depends on table public.probe"},
		{"G2: a shared dependency of another database whose object is a subscription that does not exist", shdependProbe(otherDatabase, "'pg_subscription'::regclass", absentOID, "'pg_authid'::regclass", probeRole),
			cellCount(otherDependency)},
		{"G3: a shared dependency of another database whose object is a tablespace that does not exist", shdependProbe(otherDatabase, "'pg_tablespace'::regclass", absentOID, "'pg_authid'::regclass", probeRole),
			cellCount(otherDependency)},
		{"G4: a shared dependency of another database whose object is a role that does not exist", shdependProbe(otherDatabase, "'pg_authid'::regclass", absentOID, "'pg_authid'::regclass", probeRole),
			cellCount(otherDependency)},
		{"G5: the row of G1 with this database, which the proof sees", shdependProbe(thisDatabase, "'pg_database'::regclass", absentOID, "'pg_authid'::regclass", probeRole), anyChange},
		{"G6: the row of G1 of a shared object (dbid 0), which the proof sees", shdependProbe("0", "'pg_database'::regclass", absentOID, "'pg_authid'::regclass", probeRole), anyChange},
		{"a comment on a subscription of a database that does not exist", orphanSubscription + "insert into pg_catalog.pg_shdescription values (" + absentOID + ", 'pg_subscription'::regclass, 'probe');\n",
			cellCount("pg_shdescription (classoid, objoid) where classoid is a shared catalog")},
	}
	for _, cell := range slices.Sorted(maps.Keys(sharedCellProbes)) {
		probe := sharedCellProbes[cell]
		want := strings.ReplaceAll(probe.line, "{role}", userObject)
		if want == "" {
			want = cellCount(cell)
		}
		cases = append(cases, struct{ name, sql, want string }{"a row in the cell " + cell, probe.sql, want})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(tc.sql), Previous: unnamedRelease}
			var out strings.Builder
			err := proveRecord(ctx, &out, pool, proof, tc.sql)
			switch tc.want {
			case "":
				want := "record 20990101000000: its migration changed nothing in the schema of previous release " + unnamedRelease + " ("
				if err != nil || !strings.HasPrefix(out.String(), want) {
					t.Errorf("proveRecord = %v with output %q, want nil and %q", err, out.String(), want)
				}
			default:
				prefix := "record 20990101000000 does not accept migration " + filepath.Base(recordedProbe) + ": it changed the schema of previous release " + unnamedRelease + ":\n"
				if err == nil || !strings.HasPrefix(err.Error(), prefix) || tc.want != anyChange && !slices.Contains(strings.Split(err.Error(), "\n"), tc.want) {
					t.Errorf("proveRecord = %v, want %q and the line %q", err, prefix, tc.want)
				}
				if out.Len() != 0 {
					t.Errorf("output = %q, want none", out.String())
				}
			}
			if got := queryText(t, dsn, state); got != original {
				t.Errorf("state after the proof = %s, want %s: the proof rolls back", got, original)
			}
		})
	}
}

// TestTheRecordProofRefusesAChangeThatOnlyItsCountByKindShows runs the record proof with a migration that
// adds one row of pg_depend and changes no other object: ALTER FUNCTION … DEPENDS ON EXTENSION. The
// proof reads each dependency, so it names the new one. It also counts pg_depend's rows by dependency
// type, so with the dependencies taken out of both of its reads through the test seam, it still refuses,
// and the refusal's one line is that count. Not parallel: it replaces the seam.
func TestTheRecordProofRefusesAChangeThatOnlyItsCountByKindShows(t *testing.T) {
	dsn := testdb.PlainDatabase(t, "rollback_check_count")
	execAll(t, dsn, fenceFixture)
	const sql = "alter function legion_tree_fence() depends on extension plpgsql;\n"
	const dependents = "select count(*) from pg_depend where deptype = 'x'"
	line := queryText(t, dsn, "select format('  changed count pg_depend deptype x from %s to %s', n, n + 1) from ("+dependents+") c(n)")
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(sql), Previous: unnamedRelease}
	header := "record 20990101000000 does not accept migration " + filepath.Base(recordedProbe) + ": it changed the schema of previous release " + unnamedRelease + ":\n"
	const named = "  added dependency function public.legion_tree_fence() depends on extension plpgsql"
	var out strings.Builder
	if err := proveRecord(ctx, &out, pool, proof, sql); err == nil || err.Error() != header+named+"\n"+line {
		t.Errorf("proveRecord = %v, want %q", err, header+named+"\n"+line)
	}
	shipped := readSchema
	t.Cleanup(func() { readSchema = shipped })
	readSchema = func(ctx context.Context, tx *pg.MigrationTx) ([]schemaObject, error) {
		objects, err := shipped(ctx, tx)
		return slices.DeleteFunc(objects, func(object schemaObject) bool { return object.kind == "dependency" }), err
	}
	if err := proveRecord(ctx, &out, pool, proof, sql); err == nil || err.Error() != header+line {
		t.Errorf("proveRecord with no dependency read = %v, want %q", err, header+line)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none", out.String())
	}
	if got := queryText(t, dsn, "select format('  changed count pg_depend deptype x from %s to %s', n, n + 1) from ("+dependents+") c(n)"); got != line {
		t.Errorf("after the proof the count line would be %q, want %q: the proof rolls back", got, line)
	}
}

// catalogRead says through which relation the record proof reads the rows of a table of pg_catalog,
// the table itself where from is empty; which rows it reads, and how; and which rows it leaves out,
// and why, where it leaves out any.
type catalogRead struct{ from, how, leaves string }

// orphans is the leaves of a table whose rows the record proof reads with the objects they belong to:
// a row that belongs to no such object, which only a direct write of the catalog makes, is in no read,
// but the proof counts each table that it reads, so such a row changes a count.
func orphans(object string) string {
	return "a row of no " + object + ", which only a direct write of the catalog makes; the count of the table takes it"
}

// otherDatabases is the reason that the record proof reads no row of another database, or of its
// settings, subscriptions, comments or security labels; it reads their shared dependencies.
const otherDatabases = "the replay's other tests make, change and drop other databases on the same server while the proof runs READ COMMITTED"

// catalogReads names each table of pg_catalog whose rows the record proof reads, which rows and how,
// and which rows it leaves out and why; catalogExclusions names each table whose rows it does not read,
// and why. TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot requires each table of pg_catalog on the
// test server to be in exactly one of them, the proof's query to name each table of catalogReads before
// its counts, and the query to count each such table. So a table that a later PostgreSQL adds fails the
// test until someone decides how the proof reads it.
var catalogReads = map[string]catalogRead{
	"pg_aggregate":             {"", "the row of each aggregate, with its function", orphans("function")},
	"pg_am":                    {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_amop":                  {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_amproc":                {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_attrdef":               {"", "each column default, with its column", orphans("column")},
	"pg_attribute":             {"", "each column of a relation other than an index or TOAST table; each system and dropped column with its relation; each column of an index with the index, and of a TOAST table with the relation it belongs to", orphans("relation")},
	"pg_auth_members":          {"", "every row: each role membership", ""},
	"pg_authid":                {"pg_roles", "every row: each role, through pg_roles", "no row; the password, which pg_roles shows as ********"},
	"pg_cast":                  {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_class":                 {"", "each relation other than an index or TOAST table; each index with its pg_index row; each TOAST table with the relation it belongs to", "an index with no pg_index row, or a TOAST table of no relation, which only a direct write of the catalog makes; the count of the table takes it"},
	"pg_collation":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_constraint":            {"", "each table and domain constraint, with its schema", orphans("schema")},
	"pg_conversion":            {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_database":              {"", "the row of this database", "the rows of other databases: " + otherDatabases + "; a count of sharedCells takes each row, of any database, whose owner, tablespace, or privilege's grantor or grantee does not exist"},
	"pg_db_role_setting":       {"", "each setting of this database (setdatabase its OID), and each role's setting in every database (setdatabase 0), by its role and its settings", "the settings of other databases: " + otherDatabases + "; a count of sharedCells takes each setting among these of a database or role that does not exist, which only a direct write of the catalog makes"},
	"pg_default_acl":           {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_depend":                {"", "every row: each dependency, by the names of both objects or their IDs, with its dependency type and no other column", ""},
	"pg_description":           {"", "every row: each comment, by the name of its object or its IDs, with the comment and no other column", ""},
	"pg_enum":                  {"", "each label, with its type", orphans("type")},
	"pg_event_trigger":         {"", "every row: each event trigger", ""},
	"pg_extension":             {"", "every row: each extension", ""},
	"pg_foreign_data_wrapper":  {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_foreign_server":        {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_foreign_table":         {"", "the row of each foreign table, with its relation", orphans("relation")},
	"pg_index":                 {"", "each index, with its pg_class row", orphans("relation")},
	"pg_inherits":              {"", "each parent of a table or an index, with the child", orphans("relation")},
	"pg_init_privs":            {"", "every row: the initial privileges of each object, by the name of the object or its IDs, with the privilege type and the privileges and no other column", ""},
	"pg_language":              {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_largeobject_metadata":  {"", "every row: the owner and privileges of each large object, not its data", ""},
	"pg_namespace":             {"", "each schema other than a temporary schema (pg_temp_N, pg_toast_temp_N), and each temporary schema whose owner is not the bootstrap superuser or that has privileges", "a temporary schema as PostgreSQL makes it, owned by the bootstrap superuser with no privileges: PostgreSQL makes one the first time a session makes a temporary object and keeps it after the session, so a migration that makes and drops a temporary table adds one; the objects in a temporary schema are read"},
	"pg_opclass":               {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_operator":              {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_opfamily":              {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_parameter_acl":         {"", "every row: each privilege on a parameter", ""},
	"pg_partitioned_table":     {"", "the row of each partitioned table, with its relation", orphans("relation")},
	"pg_policy":                {"", "each policy, with its table", orphans("relation")},
	"pg_proc":                  {"", "each function, as the MD5 of its whole row's text, with its schema and its aggregate row", orphans("schema")},
	"pg_publication":           {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_publication_namespace": {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_publication_rel":       {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_range":                 {"", "each range, with its type", orphans("type")},
	"pg_rewrite":               {"", "each rule, as the MD5 of its whole row's text, with its relation", orphans("relation")},
	"pg_seclabel":              {"", "every row: each security label, by the name of its object or its IDs and its provider, with the label and no other column", ""},
	"pg_sequence":              {"", "the row of each sequence, with its relation", orphans("relation")},
	"pg_shdepend":              {"", "every row: each shared dependency, of every database and of shared objects (dbid 0), by the names of both objects or their IDs, with the name of its database where that is another, and with its dependency type and no other column; an object in another database's catalogs by its IDs", ""},
	"pg_shdescription":         {"", "every row but the comments on databases other than this one and on subscriptions other than this database's: each comment, by the name of its object or its IDs, with the comment and no other column", "the comments on other databases and on their subscriptions: " + otherDatabases + "; a count of sharedCells takes each comment among these on a database or subscription that does not exist, or on a subscription of a database that does not exist, which only a direct write of the catalog makes"},
	"pg_shseclabel":            {"", "every row but the security labels on databases other than this one and on subscriptions other than this database's: each security label, by the name of its object or its IDs and its provider, with the label and no other column", "the security labels on other databases and on their subscriptions: " + otherDatabases + "; a count of sharedCells takes each security label among these on a database or subscription that does not exist, or on a subscription of a database that does not exist, which only a direct write of the catalog makes"},
	"pg_statistic_ext":         {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_subscription":          {"", "each subscription of this database, without the position that its apply worker skips to and clears", "the subscriptions of other databases: " + otherDatabases + "; a count of sharedCells takes each subscription among these of a database or owner that does not exist, which only a direct write of the catalog makes"},
	"pg_tablespace":            {"", "every row: each tablespace", ""},
	"pg_transform":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_trigger":               {"", "each trigger, internal or not, with its table", orphans("relation")},
	"pg_ts_config":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_ts_config_map":         {"", "every row: each text search mapping, by configuration, token type and entry", ""},
	"pg_ts_dict":               {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_ts_parser":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_ts_template":           {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_type":                  {"", "each type other than a relation's row type or an array type, with its schema; a relation's row type with its relation; an array type with its element type", "a row type of no relation or an array type of no type, which only a direct write of the catalog makes; the count of the table takes it"},
	"pg_user_mapping":          {"", "every row, by pg_describe_object's name and the row's text", ""},
}

var catalogExclusions = map[string]string{
	"pg_largeobject":        "the data of large objects, which is data like the rows of a table; pg_largeobject_metadata is read",
	"pg_replication_origin": "replication origins belong to the whole server, where the replay's other tests run at the same time",
	"pg_statistic":          "column statistics, which ANALYZE and autovacuum write",
	"pg_statistic_ext_data": "the data of statistics objects, which ANALYZE writes; the objects, in pg_statistic_ext, are read",
	"pg_subscription_rel":   "replication state: the apply worker writes the sync state and position of each table of a subscription",
}

// sharedColumn is a column of a shared catalog (relisshared) whose type can hold the OID of an object:
// oid, oid[], oidvector, aclitem[] or a reg* type. own says that it is the catalog's primary key alone,
// the row's own OID; target is the catalog that pg_get_catalog_foreign_keys says it refers to, and
// optional says that the function lets it be 0.
type sharedColumn struct {
	catalog, column, typ, target string
	optional, own                bool
}

// sharedColumnsQuery lists each sharedColumn on the server, in the order of the catalogs and columns.
const sharedColumnsQuery = `with keys as (
  select f.fktable::pg_catalog.oid as fktable, f.fkcols[1] as col, f.pktable::pg_catalog.text as target, f.is_opt
    from pg_catalog.pg_get_catalog_foreign_keys() f where pg_catalog.cardinality(f.fkcols) = 1 and not f.is_array
)
select c.relname::pg_catalog.text, a.attname::pg_catalog.text, a.atttypid::pg_catalog.regtype::pg_catalog.text,
  coalesce(k.target, ''), coalesce(k.is_opt, false),
  exists (select from pg_catalog.pg_index x where x.indrelid = c.oid and x.indisprimary and x.indnatts = 1 and x.indkey[0] = a.attnum)
  from pg_catalog.pg_class c join pg_catalog.pg_attribute a on a.attrelid = c.oid
  left join keys k on k.fktable = c.oid and k.col = a.attname::pg_catalog.text
 where c.relisshared and c.relkind = 'r' and a.attnum > 0 and not a.attisdropped
   and (a.atttypid::pg_catalog.regtype::pg_catalog.text in ('oid', 'oid[]', 'oidvector', 'aclitem[]')
        or a.atttypid::pg_catalog.regtype::pg_catalog.text ~ '^reg')
 order by c.relname, a.attnum`

func sharedColumns(ctx context.Context, t *testing.T, db catalogQuerier) []sharedColumn {
	t.Helper()
	rows, err := db.Query(ctx, sharedColumnsQuery)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sharedColumn, error) {
		var c sharedColumn
		err := row.Scan(&c.catalog, &c.column, &c.typ, &c.target, &c.optional, &c.own)
		return c, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("the listing of the shared catalogs' columns that can hold an OID read no column")
	}
	return columns
}

// sharedCell is a cell of the references that the rows of the shared catalogs hold to other objects.
// name is the catalog, the reference (a column, or a class column and its object column) and, where the
// catalog has a column of a database or the reference is a class and an object, which rows: those whose
// database is 0, this database or another database that exists (a database that does not exist is the
// cell of the column of a database), and those whose class is a shared catalog, a catalog of a database
// or no catalog. count is the name of the record proof's count of the cell's rows whose reference names
// no object; own says that the cell is the catalog's own OID; a cell with neither is a column that the
// test cannot tell what it refers to.
type sharedCell struct {
	name, count string
	own         bool
}

// sharedCellsOf makes the cells of columns: one for each column of the row's own OID, each column of a
// database, and each column that the test cannot tell what it refers to; and, for each other reference,
// one for each scope of its catalog's column of a database and each kind of class. It names the problems
// it finds in columns.
func sharedCellsOf(columns []sharedColumn) ([]sharedCell, []string) {
	targets := map[string]string{"pg_authid": "role", "pg_class": "shared object", "pg_database": "database", "pg_tablespace": "tablespace"}
	databases, objects := map[string]sharedColumn{}, map[string]bool{}
	var problems []string
	for _, c := range columns {
		switch c.target {
		case "pg_database":
			if d, found := databases[c.catalog]; found {
				problems = append(problems, "pg_catalog."+c.catalog+" has two columns of a database, "+d.column+" and "+c.column)
			}
			databases[c.catalog] = c
		case "pg_class":
			objects[c.catalog+" "+strings.Replace(c.column, "class", "obj", 1)] = true
		}
	}
	var cells []sharedCell
	for _, c := range columns {
		reference, target := c.column, targets[c.target]
		switch {
		case c.own:
			cells = append(cells, sharedCell{name: c.catalog + " " + c.column, own: true})
			continue
		case c.target == "" && objects[c.catalog+" "+c.column]:
			continue
		case c.target == "pg_class":
			object := strings.Replace(c.column, "class", "obj", 1)
			if !slices.ContainsFunc(columns, func(o sharedColumn) bool {
				return o.catalog == c.catalog && o.column == object && o.target == "" && !o.own
			}) {
				problems = append(problems, "pg_catalog."+c.catalog+"."+c.column+" refers to pg_class, but the catalog has no column "+object+" of the object")
			}
			reference = "(" + c.column + ", " + object + ")"
		case c.typ == "aclitem[]":
			target = "role"
		case c.target == "":
			cells = append(cells, sharedCell{name: c.catalog + " " + c.column})
			continue
		case target == "":
			target = c.target
		}
		scopes, classes := []string{""}, []string{""}
		if d, found := databases[c.catalog]; found && d.column != c.column {
			scopes = []string{"this database", "another database"}
			if d.optional {
				scopes = append([]string{"0"}, scopes...)
			}
		}
		if c.target == "pg_class" {
			classes = []string{"a shared catalog", "a catalog of a database", "no catalog"}
		}
		for _, scope := range scopes {
			for _, class := range classes {
				var where []string
				if scope != "" {
					where = append(where, databases[c.catalog].column+" is "+scope)
				}
				if class != "" {
					where = append(where, c.column+" is "+class)
				}
				qualifier := ""
				if len(where) > 0 {
					qualifier = " where " + strings.Join(where, " and ")
				}
				cells = append(cells, sharedCell{name: c.catalog + " " + reference + qualifier, count: c.catalog + " " + reference + " of no " + target + qualifier})
			}
		}
	}
	return cells, problems
}

const (
	ownOID          = "own: the row's own OID, which refers to no other object"
	readThisObject  = "read: the proof reads every row of pg_shdepend, and names an object of this database that does not exist by its IDs"
	readOtherObject = "read: the proof reads every row of pg_shdepend, and names an object of another database by that database and the object's IDs: the object is in that database's catalogs, which the proof cannot read"
)

// sharedCells says, for each cell of the references that the rows of the shared catalogs hold, how the
// record proof takes the cell's rows whose reference names no object, which only a direct write of the
// catalog makes: "counted by" its count of them, "read:" by the read of the whole catalog, or, with the
// reason, "own:" the row's own OID or "limit:" the proof cannot.
// TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot makes the cells from the test server's catalogs
// (sharedCellsOf) and requires each to be here, with the count that the test names it and that the
// proof's query makes, and each counted or read cell to have a probe in sharedCellProbes.
var sharedCells = map[string]string{
	"pg_auth_members oid":                               ownOID,
	"pg_auth_members roleid":                            "counted by pg_auth_members roleid of no role",
	"pg_auth_members member":                            "counted by pg_auth_members member of no role",
	"pg_auth_members grantor":                           "counted by pg_auth_members grantor of no role",
	"pg_authid oid":                                     ownOID,
	"pg_database oid":                                   ownOID,
	"pg_database datdba":                                "counted by pg_database datdba of no role",
	"pg_database dattablespace":                         "counted by pg_database dattablespace of no tablespace",
	"pg_database datacl":                                "counted by pg_database datacl of no role",
	"pg_db_role_setting setdatabase":                    "counted by pg_db_role_setting setdatabase of no database",
	"pg_db_role_setting setrole where setdatabase is 0": "counted by pg_db_role_setting setrole of no role where setdatabase is 0",
	"pg_db_role_setting setrole where setdatabase is this database":    "counted by pg_db_role_setting setrole of no role where setdatabase is this database",
	"pg_db_role_setting setrole where setdatabase is another database": "counted by pg_db_role_setting setrole of no role where setdatabase is another database",
	"pg_parameter_acl oid":          ownOID,
	"pg_parameter_acl paracl":       "counted by pg_parameter_acl paracl of no role",
	"pg_replication_origin roident": ownOID,
	"pg_shdepend dbid":              "counted by pg_shdepend dbid of no database",
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a shared catalog":                                "counted by pg_shdepend (classid, objid) of no shared object where dbid is 0 and classid is a shared catalog",
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a catalog of a database":                         "counted by pg_shdepend (classid, objid) of no shared object where dbid is 0 and classid is a catalog of a database",
	"pg_shdepend (classid, objid) where dbid is 0 and classid is no catalog":                                      "counted by pg_shdepend (classid, objid) of no shared object where dbid is 0 and classid is no catalog",
	"pg_shdepend (classid, objid) where dbid is this database and classid is a shared catalog":                    "counted by pg_shdepend (classid, objid) of no shared object where dbid is this database and classid is a shared catalog",
	"pg_shdepend (classid, objid) where dbid is this database and classid is a catalog of a database":             readThisObject,
	"pg_shdepend (classid, objid) where dbid is this database and classid is no catalog":                          "counted by pg_shdepend (classid, objid) of no shared object where dbid is this database and classid is no catalog",
	"pg_shdepend (classid, objid) where dbid is another database and classid is a shared catalog":                 "counted by pg_shdepend (classid, objid) of no shared object where dbid is another database and classid is a shared catalog",
	"pg_shdepend (classid, objid) where dbid is another database and classid is a catalog of a database":          readOtherObject,
	"pg_shdepend (classid, objid) where dbid is another database and classid is no catalog":                       "counted by pg_shdepend (classid, objid) of no shared object where dbid is another database and classid is no catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a shared catalog":                       "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is 0 and refclassid is a shared catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a catalog of a database":                "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is 0 and refclassid is a catalog of a database",
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is no catalog":                             "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is 0 and refclassid is no catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a shared catalog":           "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is this database and refclassid is a shared catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a catalog of a database":    "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is this database and refclassid is a catalog of a database",
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is no catalog":                 "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is this database and refclassid is no catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a shared catalog":        "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is another database and refclassid is a shared catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a catalog of a database": "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is another database and refclassid is a catalog of a database",
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is no catalog":              "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is another database and refclassid is no catalog",
	"pg_shdescription (classoid, objoid) where classoid is a shared catalog":                                      "counted by pg_shdescription (classoid, objoid) of no shared object where classoid is a shared catalog",
	"pg_shdescription (classoid, objoid) where classoid is a catalog of a database":                               "counted by pg_shdescription (classoid, objoid) of no shared object where classoid is a catalog of a database",
	"pg_shdescription (classoid, objoid) where classoid is no catalog":                                            "counted by pg_shdescription (classoid, objoid) of no shared object where classoid is no catalog",
	"pg_shseclabel (classoid, objoid) where classoid is a shared catalog":                                         "counted by pg_shseclabel (classoid, objoid) of no shared object where classoid is a shared catalog",
	"pg_shseclabel (classoid, objoid) where classoid is a catalog of a database":                                  "counted by pg_shseclabel (classoid, objoid) of no shared object where classoid is a catalog of a database",
	"pg_shseclabel (classoid, objoid) where classoid is no catalog":                                               "counted by pg_shseclabel (classoid, objoid) of no shared object where classoid is no catalog",
	"pg_subscription oid":                                        ownOID,
	"pg_subscription subdbid":                                    "counted by pg_subscription subdbid of no database",
	"pg_subscription subowner where subdbid is this database":    "counted by pg_subscription subowner of no role where subdbid is this database",
	"pg_subscription subowner where subdbid is another database": "counted by pg_subscription subowner of no role where subdbid is another database",
	"pg_tablespace oid":                                          ownOID,
	"pg_tablespace spcowner":                                     "counted by pg_tablespace spcowner of no role",
	"pg_tablespace spcacl":                                       "counted by pg_tablespace spcacl of no role",
}

// cellProbe is a migration that writes one row into a cell of sharedCells, whose reference names no
// object, with absentOID where it can. line is the line of the proof's refusal that it must make, with
// {role} for the test role as pg_describe_object names it; where line is empty, it is the cell's count,
// from 0 to 1.
type cellProbe struct{ sql, line string }

const (
	probeRole     = "(select oid from pg_roles where rolname = current_user)"
	thisDatabase  = "(select oid from pg_database where datname = current_database())"
	otherDatabase = "(select oid from pg_database where datname = 'template1')"
	authid        = "'pg_authid'::regclass"
	// anyChange is the want of a gap case that the proof must refuse, whatever it names.
	anyChange = "any change"
)

func shdependProbe(database, class, object, refclass, refobject string) string {
	return "insert into pg_catalog.pg_shdepend values (" + database + ", " + class + ", " + object + ", 0, " + refclass + ", " + refobject + ", 'o');\n"
}

// subscriptionProbe inserts a copy of gapFixture's subscription probe_sub with OID absentOID and the
// columns in fields, the arguments of a jsonb_build_object.
func subscriptionProbe(fields string) string {
	return "insert into pg_catalog.pg_subscription select (pg_catalog.jsonb_populate_record(s, pg_catalog.jsonb_build_object('oid', " + absentOID + ", " + fields +
		"))).* from pg_catalog.pg_subscription s where s.subname = 'probe_sub';\n"
}

// sharedCellProbes writes a row into each cell of sharedCells that the record proof counts or reads.
// TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade runs the proof with each.
var sharedCellProbes = map[string]cellProbe{
	"pg_auth_members roleid":    {sql: "insert into pg_catalog.pg_auth_members values (" + absentOID + ", " + absentOID + ", " + probeRole + ", " + probeRole + ", false, true, true);\n"},
	"pg_auth_members member":    {sql: "insert into pg_catalog.pg_auth_members values (" + absentOID + ", 'pg_monitor'::regrole, " + absentOID + ", " + probeRole + ", false, true, true);\n"},
	"pg_auth_members grantor":   {sql: "insert into pg_catalog.pg_auth_members values (" + absentOID + ", 'pg_monitor'::regrole, " + probeRole + ", " + absentOID + ", false, true, true);\n"},
	"pg_database datdba":        {sql: "update pg_catalog.pg_database set datdba = " + absentOID + " where datname = current_database();\n"},
	"pg_database dattablespace": {sql: "update pg_catalog.pg_database set dattablespace = " + absentOID + " where datname = current_database();\n"},
	"pg_database datacl": {sql: "update pg_catalog.pg_database set datacl = array[pg_catalog.makeaclitem(" + absentOID + ", " + probeRole +
		", 'CONNECT', false)] where datname = current_database();\n"},
	"pg_db_role_setting setdatabase":                                   {sql: "insert into pg_catalog.pg_db_role_setting values (" + absentOID + ", 0, '{work_mem=8MB}');\n"},
	"pg_db_role_setting setrole where setdatabase is 0":                {sql: "insert into pg_catalog.pg_db_role_setting values (0, " + absentOID + ", '{work_mem=8MB}');\n"},
	"pg_db_role_setting setrole where setdatabase is this database":    {sql: "insert into pg_catalog.pg_db_role_setting values (" + thisDatabase + ", " + absentOID + ", '{work_mem=8MB}');\n"},
	"pg_db_role_setting setrole where setdatabase is another database": {sql: "insert into pg_catalog.pg_db_role_setting values (" + otherDatabase + ", " + absentOID + ", '{work_mem=8MB}');\n"},
	"pg_parameter_acl paracl": {sql: "insert into pg_catalog.pg_parameter_acl values (" + absentOID + ", 'probe.gap', array[pg_catalog.makeaclitem(" + absentOID + ", " + probeRole +
		", 'SET', false)]);\n"},
	"pg_shdepend dbid": {sql: shdependProbe(absentOID, "'pg_class'::regclass", "'public.probe'::regclass", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a shared catalog":             {sql: shdependProbe("0", "'pg_subscription'::regclass", absentOID, authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a catalog of a database":      {sql: shdependProbe("0", "'pg_class'::regclass", "'public.probe'::regclass", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is 0 and classid is no catalog":                   {sql: shdependProbe("0", absentOID, "1", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is this database and classid is a shared catalog": {sql: shdependProbe(thisDatabase, "'pg_subscription'::regclass", absentOID, authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is this database and classid is a catalog of a database": {shdependProbe(thisDatabase, "'pg_class'::regclass", absentOID, authid, probeRole),
		"  added shared dependency 1259/" + absentOID + "/0 depends on {role}"},
	"pg_shdepend (classid, objid) where dbid is this database and classid is no catalog":          {sql: shdependProbe(thisDatabase, absentOID, "1", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is another database and classid is a shared catalog": {sql: shdependProbe(otherDatabase, "'pg_database'::regclass", absentOID, authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is another database and classid is a catalog of a database": {shdependProbe(otherDatabase, "'pg_class'::regclass", absentOID, authid, probeRole),
		"  added shared dependency in database template1: 1259/" + absentOID + "/0 depends on {role}"},
	"pg_shdepend (classid, objid) where dbid is another database and classid is no catalog": {sql: shdependProbe(otherDatabase, absentOID, "1", authid, probeRole)},
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a shared catalog": {sql: shdependProbe("0", "'pg_database'::regclass", thisDatabase, authid, absentOID)},
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a catalog of a database": {sql: shdependProbe("0", "'pg_database'::regclass", thisDatabase,
		"'pg_class'::regclass", "'public.probe'::regclass")},
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is no catalog": {sql: shdependProbe("0", "'pg_database'::regclass", thisDatabase, absentOID, "1")},
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a shared catalog": {sql: shdependProbe(thisDatabase, "'pg_class'::regclass", "'public.probe'::regclass",
		authid, absentOID)},
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a catalog of a database": {sql: shdependProbe(thisDatabase, "'pg_class'::regclass", "'public.probe'::regclass",
		"'pg_class'::regclass", "'public.probe'::regclass")},
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is no catalog": {sql: shdependProbe(thisDatabase, "'pg_class'::regclass", "'public.probe'::regclass",
		absentOID, "1")},
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a shared catalog": {sql: shdependProbe(otherDatabase, "'pg_class'::regclass", "'pg_catalog.pg_class'::regclass",
		authid, absentOID)},
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a catalog of a database": {sql: shdependProbe(otherDatabase, "'pg_class'::regclass", "'pg_catalog.pg_class'::regclass",
		"'pg_class'::regclass", "'public.probe'::regclass")},
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is no catalog": {sql: shdependProbe(otherDatabase, "'pg_class'::regclass", "'pg_catalog.pg_class'::regclass",
		absentOID, "1")},
	"pg_shdescription (classoid, objoid) where classoid is a shared catalog":        {sql: "insert into pg_catalog.pg_shdescription values (" + absentOID + ", 'pg_subscription'::regclass, 'probe');\n"},
	"pg_shdescription (classoid, objoid) where classoid is a catalog of a database": {sql: "insert into pg_catalog.pg_shdescription values ('public.probe'::regclass, 'pg_class'::regclass, 'probe');\n"},
	"pg_shdescription (classoid, objoid) where classoid is no catalog":              {sql: "insert into pg_catalog.pg_shdescription values (1, " + absentOID + ", 'probe');\n"},
	"pg_shseclabel (classoid, objoid) where classoid is a shared catalog":           {sql: "insert into pg_catalog.pg_shseclabel values (" + absentOID + ", 'pg_database'::regclass, 'probe_provider', 'probe');\n"},
	"pg_shseclabel (classoid, objoid) where classoid is a catalog of a database":    {sql: "insert into pg_catalog.pg_shseclabel values ('public.probe'::regclass, 'pg_class'::regclass, 'probe_provider', 'probe');\n"},
	"pg_shseclabel (classoid, objoid) where classoid is no catalog":                 {sql: "insert into pg_catalog.pg_shseclabel values (1, " + absentOID + ", 'probe_provider', 'probe');\n"},
	"pg_subscription subdbid":                                    {sql: subscriptionProbe(`'subdbid', ` + absentOID)},
	"pg_subscription subowner where subdbid is this database":    {sql: subscriptionProbe(`'subdbid', ` + thisDatabase + `, 'subname', 'probe_sub_gap', 'subowner', ` + absentOID)},
	"pg_subscription subowner where subdbid is another database": {sql: subscriptionProbe(`'subdbid', ` + otherDatabase + `, 'subname', 'probe_sub_gap', 'subowner', ` + absentOID)},
	"pg_tablespace spcowner": {sql: `insert into pg_catalog.pg_tablespace select (jsonb_populate_record(t, '{"oid": ` + absentOID + `, "spcname": "probe_gap", "spcowner": ` + absentOID +
		`}')).* from pg_catalog.pg_tablespace t where t.spcname = 'pg_default';` + "\n"},
	"pg_tablespace spcacl": {sql: "insert into pg_catalog.pg_tablespace values (" + absentOID + ", 'probe_gap', " + probeRole + ", array[pg_catalog.makeaclitem(" + absentOID + ", " + probeRole +
		", 'CREATE', false)], null);\n"},
}

// sharedCellProblems names each cell of cells, the cells on the server, that matrix does not list; that
// it lists as counted by a count other than the cell's, or by one that is not among query's counts; as
// read, where the cell is no reference or reads says not that the proof reads every row of its catalog;
// as the row's own OID where it is not, or with no reason; or as anything else. It names each counted or
// read cell that probes writes no row into, or whose read probe names no line; and each cell that matrix
// or probes lists but cells lacks.
func sharedCellProblems(cells []sharedCell, matrix map[string]string, probes map[string]cellProbe, reads map[string]catalogRead, query string) []string {
	counts := ""
	if i := strings.Index(query, "select 'count'"); i >= 0 {
		counts = query[i:]
	}
	var problems []string
	named := map[string]bool{}
	for _, cell := range cells {
		named[cell.name] = true
		status, listed := matrix[cell.name]
		catalog, _, _ := strings.Cut(cell.name, " ")
		count, counted := strings.CutPrefix(status, "counted by ")
		read, isRead := strings.CutPrefix(status, "read: ")
		own, isOwn := strings.CutPrefix(status, "own: ")
		limit, isLimit := strings.CutPrefix(status, "limit: ")
		switch {
		case !listed:
			problems = append(problems, "the rows of "+cell.name+" are neither counted nor read by the record proof, and the test gives no reason")
		case counted && count != cell.count:
			problems = append(problems, cell.name+" is listed as counted by "+count+", but its count is "+cmp.Or(cell.count, "none")+" on this server")
		case counted && !strings.Contains(counts, "select 'count', '"+count+"', "):
			problems = append(problems, cell.name+"'s count, "+count+", is not among the record proof's counts")
		case isRead && (read == "" || cell.count == ""):
			problems = append(problems, cell.name+" is listed as read with no word on how, or it is no reference")
		case isRead && !strings.HasPrefix(reads[catalog].how, "every row"):
			problems = append(problems, cell.name+" is listed as read, but the record proof does not read every row of pg_catalog."+catalog)
		case isOwn && (own == "" || !cell.own):
			problems = append(problems, cell.name+" is listed as the row's own OID, but it is not, or the test gives no reason")
		case isLimit && limit == "":
			problems = append(problems, cell.name+" is listed as a limit with no reason")
		case !counted && !isRead && !isOwn && !isLimit:
			problems = append(problems, cell.name+" is listed as "+status+", which is neither counted by, read, own nor limit")
		}
		if probe, probed := probes[cell.name]; listed && (counted || isRead) && !probed {
			problems = append(problems, cell.name+" has no probe that writes a row into it")
		} else if isRead && probed && probe.line == "" {
			problems = append(problems, cell.name+" has a probe that names no line of the read")
		}
	}
	for listed := range matrix {
		if !named[listed] {
			problems = append(problems, listed+" is listed, but it is not a cell on this server")
		}
	}
	for probed := range probes {
		if !named[probed] {
			problems = append(problems, "the probe of "+probed+" writes into a cell that is not on this server")
		}
	}
	slices.Sort(problems)
	return problems
}

// catalogCoverageProblems names each table of tables, the tables of pg_catalog, that is in neither or
// both of reads, catalogReads in the test, and catalogExclusions; that reads lists but query names in
// no FROM or JOIN before its first count, or counts under no name that starts with the table's; or
// whose read takes not every row and says not which rows it leaves out; and each table that the two
// list but tables lacks.
func catalogCoverageProblems(reads map[string]catalogRead, tables []string, query string) []string {
	named, counts := query, ""
	if i := strings.Index(query, "select 'count'"); i >= 0 {
		named, counts = query[:i], query[i:]
	}
	var problems []string
	for _, table := range tables {
		read, isRead := reads[table]
		why, excluded := catalogExclusions[table]
		from := cmp.Or(read.from, table)
		switch {
		case !isRead && !excluded:
			problems = append(problems, "pg_catalog."+table+" is neither read row by row by the record proof nor excluded with a reason")
		case isRead && excluded:
			problems = append(problems, "pg_catalog."+table+" is both read ("+read.how+") and excluded ("+why+")")
		case excluded && why == "":
			problems = append(problems, "pg_catalog."+table+" is excluded with no reason")
		case isRead && !regexp.MustCompile(`\b(from|join) `+regexp.QuoteMeta(from)+`\b`).MatchString(named):
			problems = append(problems, "pg_catalog."+table+" is listed as read ("+read.how+"), but the record proof's query names "+from+" in no from or join before its counts")
		case isRead && !regexp.MustCompile(`select 'count', '`+regexp.QuoteMeta(table)+`[ ']`).MatchString(counts):
			problems = append(problems, "pg_catalog."+table+" is listed as read ("+read.how+"), but the record proof's query counts none of its rows, so a row that no read takes would change nothing")
		case isRead && !strings.HasPrefix(read.how, "every row") && read.leaves == "":
			problems = append(problems, "pg_catalog."+table+" is listed as read ("+read.how+"), which is not every row, with no word on the rows it leaves out")
		}
	}
	for _, listed := range slices.Concat(slices.Collect(maps.Keys(reads)), slices.Collect(maps.Keys(catalogExclusions))) {
		if !slices.Contains(tables, listed) {
			problems = append(problems, "pg_catalog."+listed+" is listed, but it is not a table of pg_catalog on this server")
		}
	}
	slices.Sort(problems)
	return problems
}

type catalogQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func pgCatalogTables(ctx context.Context, t *testing.T, db catalogQuerier) []string {
	t.Helper()
	return catalogTables(ctx, t, db, "relnamespace = 'pg_catalog'::pg_catalog.regnamespace", "pg_catalog's tables")
}

func catalogTables(ctx context.Context, t *testing.T, db catalogQuerier, where, what string) []string {
	t.Helper()
	rows, err := db.Query(ctx, "select relname from pg_catalog.pg_class where "+where+" and relkind = 'r' order by relname")
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("the listing of " + what + " read no table")
	}
	return tables
}

// TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot lists each table of pg_catalog on the test server
// and requires each to be in exactly one of catalogReads and catalogExclusions, with a reason for each
// exclusion, and the record proof's query to name each table that it reads before its counts and to
// count it, and a read of not every row to say which rows it leaves out. Four controls show that the
// check fails: a table made in pg_catalog in a transaction that rolls back, as a later PostgreSQL could
// add one, a query that no longer names pg_ts_config_map, a query that no longer counts pg_attrdef, and
// a read of pg_attrdef, which is not every row, that says not which rows it leaves out. It also makes
// the cells of the references that the shared catalogs' rows hold from the test server's catalogs
// (sharedCellsOf), and requires each cell to be in sharedCells: counted, with the count that the test
// names it and that the query makes; read, where the test says that the query reads every row of the
// catalog; or with a reason. Each counted or read cell must have a probe in sharedCellProbes. For each
// cell, a control shows that the check fails without its entry, without its count in the query, and
// without its probe; others show that it fails on a read of pg_shdepend that takes not every row, and
// on a column that a later PostgreSQL adds.
func TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	dsn := testdb.PlainDatabase(t, "rollback_check_catalogs")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tables := pgCatalogTables(ctx, t, conn)
	if problems := catalogCoverageProblems(catalogReads, tables, catalogSchema); len(problems) > 0 {
		t.Errorf("the record proof's read of the %d tables of pg_catalog:\n%s", len(tables), strings.Join(problems, "\n"))
	}
	t.Run("a table that a later PostgreSQL adds", func(t *testing.T) {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, statement := range []string{"set local allow_system_table_mods = on", "create table pg_catalog.probe_new_catalog (a integer)"} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		got := catalogCoverageProblems(catalogReads, pgCatalogTables(ctx, t, tx), catalogSchema)
		want := []string{"pg_catalog.probe_new_catalog is neither read row by row by the record proof nor excluded with a reason"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("a read that the query no longer makes", func(t *testing.T) {
		got := catalogCoverageProblems(catalogReads, tables, strings.ReplaceAll(catalogSchema, "pg_ts_config_map", "pg_ts_config_map_elsewhere"))
		want := []string{"pg_catalog.pg_ts_config_map is listed as read (" + catalogReads["pg_ts_config_map"].how +
			"), but the record proof's query names pg_ts_config_map in no from or join before its counts"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("a count that the query no longer makes", func(t *testing.T) {
		got := catalogCoverageProblems(catalogReads, tables, strings.ReplaceAll(catalogSchema, "select 'count', 'pg_attrdef'", "select 'count', 'pg_attrdef_elsewhere'"))
		want := []string{"pg_catalog.pg_attrdef is listed as read (" + catalogReads["pg_attrdef"].how +
			"), but the record proof's query counts none of its rows, so a row that no read takes would change nothing"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("a read of not every row that says not which rows it leaves out", func(t *testing.T) {
		reads := maps.Clone(catalogReads)
		read := reads["pg_attrdef"]
		read.leaves = ""
		reads["pg_attrdef"] = read
		got := catalogCoverageProblems(reads, tables, catalogSchema)
		want := []string{"pg_catalog.pg_attrdef is listed as read (" + read.how + "), which is not every row, with no word on the rows it leaves out"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("each reference that a shared catalog's rows hold is counted or read in each cell, or has a reason", func(t *testing.T) {
		columns := sharedColumns(ctx, t, conn)
		cells, problems := sharedCellsOf(columns)
		if len(problems) > 0 {
			t.Fatalf("the shared catalogs' columns on the test server:\n%s", strings.Join(problems, "\n"))
		}
		if problems := sharedCellProblems(cells, sharedCells, sharedCellProbes, catalogReads, catalogSchema); len(problems) > 0 {
			t.Errorf("the record proof's take of the %d cells of the references that the shared catalogs' rows hold:\n%s", len(cells), strings.Join(problems, "\n"))
		}
		check := func(t *testing.T, got, want []string) {
			t.Helper()
			if !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		}
		for _, cell := range cells {
			t.Run("a control that breaks the cell "+cell.name, func(t *testing.T) {
				matrix := maps.Clone(sharedCells)
				delete(matrix, cell.name)
				check(t, sharedCellProblems(cells, matrix, sharedCellProbes, catalogReads, catalogSchema),
					[]string{"the rows of " + cell.name + " are neither counted nor read by the record proof, and the test gives no reason"})
				if count, counted := strings.CutPrefix(sharedCells[cell.name], "counted by "); counted {
					query := strings.ReplaceAll(catalogSchema, "select 'count', '"+count+"'", "select 'count', '"+count+" elsewhere'")
					check(t, sharedCellProblems(cells, sharedCells, sharedCellProbes, catalogReads, query),
						[]string{cell.name + "'s count, " + count + ", is not among the record proof's counts"})
				}
				if _, probed := sharedCellProbes[cell.name]; probed {
					probes := maps.Clone(sharedCellProbes)
					delete(probes, cell.name)
					check(t, sharedCellProblems(cells, sharedCells, probes, catalogReads, catalogSchema), []string{cell.name + " has no probe that writes a row into it"})
				}
			})
		}
		t.Run("a read of pg_shdepend that takes not every row", func(t *testing.T) {
			reads := maps.Clone(catalogReads)
			read := reads["pg_shdepend"]
			read.how = "each row of this database"
			reads["pg_shdepend"] = read
			var want []string
			for _, cell := range cells {
				if strings.HasPrefix(sharedCells[cell.name], "read: ") {
					want = append(want, cell.name+" is listed as read, but the record proof does not read every row of pg_catalog.pg_shdepend")
				}
			}
			if len(want) == 0 {
				t.Fatal("no cell is listed as read: the control has nothing to break")
			}
			slices.Sort(want)
			check(t, sharedCellProblems(cells, sharedCells, sharedCellProbes, reads, catalogSchema), want)
		})
		t.Run("a column that a later PostgreSQL adds", func(t *testing.T) {
			for _, added := range []sharedColumn{
				{catalog: "pg_shdepend", column: "probe_ref", typ: "oid"},
				{catalog: "pg_tablespace", column: "probe_owner", typ: "regrole", target: "pg_authid"},
				{catalog: "pg_database", column: "probe_thing", typ: "oid", target: "pg_probe"},
			} {
				more, problems := sharedCellsOf(append(slices.Clone(columns), added))
				if len(problems) > 0 {
					t.Fatalf("sharedCellsOf = %q", problems)
				}
				check(t, sharedCellProblems(more, sharedCells, sharedCellProbes, catalogReads, catalogSchema),
					[]string{"the rows of " + added.catalog + " " + added.column + " are neither counted nor read by the record proof, and the test gives no reason"})
			}
		})
	})
}

// TestTheRecordProofReadsNoStateThatOtherSessionsChangeBetweenItsReads runs the record proof with a
// migration that changes nothing. Through the test seam, after the proof's first read, another session
// makes a database with a setting and a comment of its own, drops a database that has a setting and a
// comment, writes rows to the fixture's table and vacuums and analyzes it, as the replay's other tests
// and autovacuum do on the same server while a template is proved. The proof passes: it reads no other
// database, no setting or comment of another database and no statistic, and DROP DATABASE drops the
// database's settings and comments with it, so no count of rows that refer to an object that does not
// exist changes. It reads every shared dependency, of every database, and the other session records
// none: PostgreSQL records no shared dependency on the bootstrap superuser, which the test server's role
// is, as the release replay's is. The test checks that the other session did change the table's
// statistics, that the new database and its setting and comment stand, and that the dropped database is
// gone.
func TestTheRecordProofReadsNoStateThatOtherSessionsChangeBetweenItsReads(t *testing.T) {
	dsn := testdb.PlainDatabase(t, "rollback_check_busy")
	execAll(t, dsn, fenceFixture, "insert into probe select 'LEGION-' || g from generate_series(1, 100) g", "analyze probe")
	server := testdb.ServerDSN(t)
	gone, err := testdb.RandomName("rollback_check_gone")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { execAll(t, server, "drop database if exists "+gone+" with (force)") })
	execAll(t, server, "create database "+gone, "alter database "+gone+" set work_mem = '8MB'", "comment on database "+gone+" is 'probe'")
	const statistics = "select row(reltuples, relpages)::text from pg_class where oid = 'probe'::regclass"
	var before, after, other string
	reads := 0
	shipped := readSchema
	t.Cleanup(func() { readSchema = shipped })
	readSchema = func(ctx context.Context, tx *pg.MigrationTx) ([]schemaObject, error) {
		objects, err := shipped(ctx, tx)
		if reads++; reads == 1 {
			before = queryText(t, dsn, statistics)
			other = queryText(t, testdb.PlainDatabase(t, "rollback_check_other"), "select format('%I', current_database())")
			execAll(t, dsn, "alter database "+other+" set work_mem = '8MB'", "comment on database "+other+" is 'probe'",
				"insert into probe select 'LEGION-' || g from generate_series(101, 5000) g", "vacuum analyze probe")
			execAll(t, server, "drop database "+gone+" with (force)")
			after = queryText(t, dsn, statistics)
		}
		return objects, err
	}
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(makeMissingFence), Previous: unnamedRelease}
	var out strings.Builder
	err = proveRecord(ctx, &out, pool, proof, makeMissingFence)
	if reads != 2 || before == after {
		t.Fatalf("the proof read %d times and the table's statistics went from %s to %s, want 2 reads and changed statistics: the case's own premise", reads, before, after)
	}
	quoted := "'" + strings.ReplaceAll(other, "'", "''") + "'"
	if got := queryText(t, dsn, "select row((select count(*) from pg_db_role_setting s join pg_database d on d.oid = s.setdatabase where format('%I', d.datname) = "+quoted+
		"), (select count(*) from pg_shdescription c join pg_database d on c.classoid = 'pg_database'::regclass and d.oid = c.objoid where format('%I', d.datname) = "+quoted+
		"), (select count(*) from pg_database where datname = '"+gone+"'))::text"); got != "(1,1,0)" {
		t.Fatalf("the settings and comments of the other database %s, and the databases named %s, = %s, want (1,1,0): the case's own premise", other, gone, got)
	}
	want := "record 20990101000000: its migration changed nothing in the schema of previous release " + unnamedRelease + " ("
	if err != nil || !strings.HasPrefix(out.String(), want) {
		t.Errorf("proveRecord = %v with output %q, want nil and %q", err, out.String(), want)
	}
}

// TestAReplayThatCannotReadThePreviousTemplateDoesNotAcceptTheRecord runs the replay's applier where the
// record proof cannot read the previous release's template: the replay wrote no record proofs, the
// template database does not exist, or the schema read fails or holds no count, through a test seam
// in place of the catalog query. Each time the applier returns the error, prints no proof and applies
// no migration.
func TestAReplayThatCannotReadThePreviousTemplateDoesNotAcceptTheRecord(t *testing.T) {
	record := shippedTaskFenceRecord(t)
	proof := proofAgainstUnnamedRelease(record)
	server := testdb.ServerDSN(t)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) (dsn, dir string)
		want  string
	}{
		{"no record proofs", func(t *testing.T) (string, string) {
			dir := candidateMigrations(t, record.version, nil, proof)
			if err := os.Remove(filepath.Join(dir, replayRecordManifest)); err != nil {
				t.Fatal(err)
			}
			return testdb.PlainDatabase(t, "rollback_check_unread"), dir
		}, "read record proofs for rollback replay: "},
		{"a template database that does not exist", func(t *testing.T) (string, string) {
			name, err := testdb.RandomName("rollback_check_absent")
			if err != nil {
				t.Fatal(err)
			}
			dsn, err := testdb.DatabaseURL(server, name)
			if err != nil {
				t.Fatal(err)
			}
			return dsn, candidateMigrations(t, record.version, nil, proof)
		}, "open rollback test template: "},
		{"a schema read that fails", func(t *testing.T) (string, string) {
			shipped := readSchema
			t.Cleanup(func() { readSchema = shipped })
			readSchema = func(context.Context, *pg.MigrationTx) ([]schemaObject, error) {
				return nil, errors.New("probe: the catalog query failed")
			}
			return testdb.PlainDatabase(t, "rollback_check_unread"), candidateMigrations(t, record.version, nil, proof)
		}, "record 20270102020259 does not accept migration 20270102020259_task_fence_triggers.up.sql: the replay could not prove that it changes nothing in the schema of previous release " +
			unnamedRelease + ": read the schema before the migration: probe: the catalog query failed"},
		{"a schema read that holds no count", func(t *testing.T) (string, string) {
			shipped := readSchema
			t.Cleanup(func() { readSchema = shipped })
			readSchema = func(context.Context, *pg.MigrationTx) ([]schemaObject, error) {
				return []schemaObject{{"setting", "search_path", "public"}}, nil
			}
			return testdb.PlainDatabase(t, "rollback_check_uncounted"), candidateMigrations(t, record.version, nil, proof)
		}, "record 20270102020259 does not accept migration 20270102020259_task_fence_triggers.up.sql: the replay could not prove that it changes nothing in the schema of previous release " +
			unnamedRelease + ": the schema read before the migration holds no count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn, dir := tc.setup(t)
			t.Setenv(replayDSN, dsn)
			t.Setenv("LEGION_ROLLBACK_EXPECTED", "1")
			var out strings.Builder
			err := applyReplayMigrations(context.Background(), &out, dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("applyReplayMigrations = %v, want %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Errorf("output = %q, want none: no proof and no migration", out.String())
			}
			if tc.name != "a template database that does not exist" {
				if got := queryText(t, dsn, "select (pg_catalog.to_regclass('schema_version') is null)::text"); got != "true" {
					t.Errorf("schema_version absent = %s, want true: the applier applied no migration", got)
				}
			}
		})
	}
}

const probeFunctionPath = daemon + "/internal/store/migrations/20990101000000_probe_function.up.sql"
const probeColumnPath = daemon + "/internal/store/migrations/20990101000001_probe_column.up.sql"

// sameName is the refusal of a column whose name function writes without a table name in a query that
// reads the column's table: PostgreSQL then reads the new column there, or refuses the name as
// ambiguous, so no record can accept it.
func sameName(c, function string) string {
	table := c[:strings.LastIndex(c, ".")]
	return probeColumnPath + ": adds " + c + ", a name that function " + function + " writes without a table name in a query that reads " + table +
		", so the function reads the new column or fails on an ambiguous name, and no record can accept it"
}

// unreadFunction is the refusal of a column when the check cannot read a function's body, which a
// record of that function and column can accept after an audit.
func unreadFunction(c, function, why string) string {
	return probeColumnPath + ": adds " + c + ", and the rollback check cannot read whether function " + function + " writes that name without a table name, since " + why +
		"\nrecord finding: FUNCTION " + function + " UNREAD FOR " + c
}

// unresolvedName is the refusal of a column whose name function writes without a table name in a
// query inside one that reads the column's table, where a FROM item of a nearer query can have a
// column of that name, which the check does not know; a record of that function and column can accept
// it after an audit.
func unresolvedName(c, function string) string {
	table := c[:strings.LastIndex(c, ".")]
	return probeColumnPath + ": adds " + c + ", a name that function " + function + " writes without a table name in a query inside one that reads " + table +
		", where the rollback check cannot tell whether a nearer FROM item has a column of that name\nrecord finding: FUNCTION " + function + " UNRESOLVED FOR " + c
}

// TestANewColumnWhoseNameAFunctionWritesWithoutATableNameRefuses runs check on a previous release that
// creates one function and a candidate that adds a column. Where the function writes the column's name
// without a table name in a query that reads the column's table, PostgreSQL reads that name
// differently once the column exists: a PL/pgSQL parameter, DECLARE variable or OUT parameter of that
// name becomes ambiguous, an SQL function's parameter gives way to the column, and another table's
// column of that name becomes ambiguous. A parameter in a query inside one that reads the table
// refuses too. A qualified use, a query that reads another table, an INSERT's VALUES, which cannot see
// the target's columns, an SQL-standard body, which PostgreSQL resolves when it creates the function,
// and another column name pass. A body that runs EXECUTE, does not parse or is in another language
// refuses for any new column, with a finding that a record can accept, and so does a body of any form
// that runs an EXECUTE of a prepared statement or a DO block, whose SQL PostgreSQL reads only when it
// runs it. The previous release's functions are those PostgreSQL keeps by schema, name and argument
// types: a DROP of a function of that name and those types in another schema, or a DROP without
// argument types of the one function of that name there, leaves the function, and a RENAME, SET
// SCHEMA or schema RENAME keeps its body under its new name, also when a new function takes the old
// one. A replacement under another spelling of the argument types replaces the function, and a DROP
// SCHEMA with CASCADE drops the functions in it. A query reads the table where PostgreSQL can see its
// columns from the name: through a chain of WITH queries or a TABLESAMPLE, and in a subquery without
// FROM; a name in a query inside one that reads the table, below a nearer FROM item that can have a
// column of that name, refuses with a finding a record can accept, unless it is a PL/pgSQL variable,
// which such a column would already make ambiguous. A query passes where PostgreSQL cannot see the
// table's columns from the name: a subquery's projection of another table's columns, a WITH query
// named like the table, a subquery in FROM beside the table, a JOIN's ON clause that cannot see the
// table, and a MERGE's INSERT arm, which cannot see its target. A CREATE TABLE IF NOT EXISTS of the
// table creates nothing, so a column added after it is new. After a CREATE TABLE IF NOT EXISTS of a
// table that the previous release's migrations do not create, the check cannot tell whether the table
// existed, so its columns count as new. A temporary table goes to pg_temp and does not take the
// table's name; an ALTER TABLE without a schema counts as the table's, although PostgreSQL then alters
// the temporary table. A column that the previous release drops or renames to another name is new when
// the candidate adds it again, a column that the previous release gives a table by a rename or keeps
// through a SET SCHEMA is not, and the columns of a table that the candidate creates do not count.
func TestANewColumnWhoseNameAFunctionWritesWithoutATableNameRefuses(t *testing.T) {
	const issueKey = "alter table issues add column issue_key text;"
	const plpgsqlMark = "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = issue_key; end $$;"
	const issuesTable = "create table issues (key text primary key, title text); "
	for _, tc := range []struct{ name, function, column, want string }{
		{"a PL/pgSQL parameter", plpgsqlMark, issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a PL/pgSQL DECLARE variable", "create function probe_mark() returns void language plpgsql as $$ declare issue_key text := 'LEGION-1'; begin update issues set title = title where key = issue_key; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark()")},
		{"a PL/pgSQL OUT parameter", "create function probe_mark(k text, out issue_key text) language plpgsql as $$ begin issue_key := k; perform 1 from issues where key = issue_key; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"an SQL function's parameter", "create function probe_count(issue_key text) returns bigint language sql as $$ select count(*) from issues where key = issue_key $$;",
			issueKey, sameName("public.issues.issue_key", "probe_count(text)")},
		{"a parameter in a subquery of a query that reads the table", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where exists (select 1 from claims c where c.issue = issue_key); end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"another table's column in a query that reads the table", "create function probe_open() returns bigint language sql as $$ select count(*) from issues i join claims c on c.issue = i.key where state = 'open' $$;",
			"alter table issues add column state text;", sameName("public.issues.state", "probe_open()")},
		{"control: a use qualified with the function's name", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = probe_mark.issue_key; end $$;", issueKey, ""},
		{"control: a parameter in a query that reads another table", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from claims c where c.issue = issue_key; end $$;", issueKey, ""},
		{"control: a parameter in an INSERT's VALUES", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin insert into issues (key) values (issue_key); end $$;", issueKey, ""},
		{"control: a column the function does not name", plpgsqlMark, "alter table issues add column probe_note text;", ""},
		{"a body that runs EXECUTE", "create function probe_mark(k text) returns void language plpgsql as $$ begin execute 'update issues set title = title where key = $1' using k; end $$;",
			"alter table issues add column probe_note text;", unreadFunction("public.issues.probe_note", "probe_mark(text)", "its body runs EXECUTE")},
		{"a body that does not parse", "create function probe_count() returns bigint language sql as $$ select count(*) from $$;",
			"alter table issues add column probe_note text;", unreadFunction("public.issues.probe_note", "probe_count()", "its body does not parse")},
		{"a function in another language", "create function probe_mark() returns void language plpython3u as $$ pass $$;",
			"alter table issues add column probe_note text;", unreadFunction("public.issues.probe_note", "probe_mark()", "it is in language plpython3u")},
		{"an SQL function that runs EXECUTE", "create function probe_run() returns void language sql as $$ execute probe_plan $$;",
			"alter table issues add column probe_note text;", unreadFunction("public.issues.probe_note", "probe_run()", "its body runs EXECUTE")},
		{"an SQL-standard body that runs EXECUTE", "create function probe_run() returns void language sql begin atomic execute probe_plan; end;",
			"alter table issues add column probe_note text;", unreadFunction("public.issues.probe_note", "probe_run()", "its body runs EXECUTE")},
		{"a PL/pgSQL body that runs a DO block", "create function probe_mark() returns void language plpgsql as $$ begin do $do$ begin perform 1 from issues where key = 'x'; end $do$; end $$;",
			"alter table issues add column probe_note text;", unreadFunction("public.issues.probe_note", "probe_mark()", "its body runs a DO block")},
		{"an SQL function that runs a DO block", "create function probe_run() returns void language sql as $$ do $do$ begin end $do$ $$;",
			"alter table issues add column probe_note text;", unreadFunction("public.issues.probe_note", "probe_run()", "its body runs a DO block")},
		{"a function that a DROP of a function of its name and argument types in another schema leaves",
			plpgsqlMark + " create schema probe_other; create function probe_other.probe_mark(issue_key text) returns void language plpgsql as $$ begin end $$; drop function probe_other.probe_mark(text);",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a function that a DROP without argument types of the one function of its name in another schema leaves",
			plpgsqlMark + " create schema probe_other; create function probe_other.probe_mark() returns void language plpgsql as $$ begin end $$; drop function probe_other.probe_mark;",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a function renamed, with a new function under its old name",
			plpgsqlMark + " alter function probe_mark(text) rename to probe_mark_old; create function probe_mark(issue_key text) returns void language plpgsql as $$ begin end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark_old(text)")},
		{"a function moved to another schema, with a new function under its old name",
			plpgsqlMark + " create schema probe_other; alter function probe_mark(text) set schema probe_other; create function probe_mark(issue_key text) returns void language plpgsql as $$ begin end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_other.probe_mark(text)")},
		{"a function of a schema renamed, with a new function under its old name",
			"create schema probe_other; create function probe_other.probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from public.issues i where i.key = issue_key; end $$; " +
				"alter schema probe_other rename to probe_kept; create schema probe_other; create function probe_other.probe_mark(issue_key text) returns void language plpgsql as $$ begin end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_kept.probe_mark(text)")},
		{"control: a function replaced under another spelling of its argument types",
			"create function probe_mark(issue_key integer[]) returns void language plpgsql as $$ begin perform 1 from issues i where i.id = any(issue_key); end $$; " +
				"create or replace function probe_mark(issue_key int4[][]) returns void language plpgsql as $$ begin perform 1 from issues i where i.id = any(probe_mark.issue_key); end $$;",
			issueKey, ""},
		{"control: a function dropped by its name alone", plpgsqlMark + " drop function probe_mark;", issueKey, ""},
		{"control: a function of a schema dropped with CASCADE",
			"create schema probe_other; create function probe_other.probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from public.issues i where i.key = issue_key; end $$; drop schema probe_other cascade;",
			issueKey, ""},
		{"a parameter in a query that reads the table through a chain of WITH queries", "create function probe_count(issue_key text) returns bigint language sql as $$ with a as (select * from issues), b as (select * from a) select count(*) from b where key = issue_key $$;",
			issueKey, sameName("public.issues.issue_key", "probe_count(text)")},
		{"a parameter in a query that reads the table by TABLESAMPLE", "create function probe_count(issue_key text) returns bigint language sql as $$ select count(*) from issues tablesample system (100) where key = issue_key $$;",
			issueKey, sameName("public.issues.issue_key", "probe_count(text)")},
		{"a name in a subquery without FROM inside a query that reads the table", "create function probe_open() returns bigint language sql as $$ select count(*) from issues i cross join claims c where (select state) = 'open' $$;",
			"alter table issues add column state text;", sameName("public.issues.state", "probe_open()")},
		{"a name in a subquery inside a query that reads the table, below a FROM item that can have the column", "create function probe_open() returns bigint language sql as $$ select count(*) from issues i where exists (select 1 from claims c where state = 'held') $$;",
			"alter table issues add column state text;", unresolvedName("public.issues.state", "probe_open()")},
		{"an SQL function's parameter in a subquery inside a query that reads the table, below a FROM item that can have the column", "create function probe_count(issue_key text) returns bigint language sql as $$ select count(*) from issues i where exists (select 1 from claims c where c.issue = issue_key) $$;",
			issueKey, unresolvedName("public.issues.issue_key", "probe_count(text)")},
		{"a PL/pgSQL parameter in a LATERAL subquery beside the table", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i, lateral (select c.issue from claims c where c.issue = issue_key) s; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a parameter in the UPDATE arm of a MERGE into the table", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin merge into issues i using claims c on c.issue = i.key when matched then update set title = issue_key; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"control: a parameter in a query whose subquery selects another table's columns of a join with the table", "create function probe_count(issue_key text) returns bigint language sql as $$ select count(*) from (select c.* from claims c join issues i on i.key = c.issue) s where s.issue = issue_key $$;", issueKey, ""},
		{"control: a parameter in a query that reads a WITH query named like the table", "create function probe_count(issue_key text) returns bigint language sql as $$ with issues as (select 1 as n) select count(*) from issues where n = length(issue_key) $$;", issueKey, ""},
		{"control: a parameter in a subquery in FROM, which cannot see the table beside it", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i, (select c.issue from claims c where c.issue = issue_key) s where s.issue = i.key; end $$;", issueKey, ""},
		{"control: a parameter in a JOIN's ON clause, which cannot see the table before the join", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i, claims c join locks l on l.claim = c.id and l.owner = issue_key; end $$;", issueKey, ""},
		{"control: a parameter in the INSERT arm of a MERGE, which cannot see the target", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin merge into issues i using claims c on c.issue = i.key when not matched then insert (key) values (issue_key); end $$;", issueKey, ""},
		{"a parameter in a subquery in the subscript of an assignment's target", "create function probe_mark(issue_key text) returns void language plpgsql as $$ declare v text[] := '{a,b}'; begin v[(select count(*) from issues where key = issue_key)] := 'ok'; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"control: an assignment with = whose target's subscript holds =", "create function probe_mark(issue_key text) returns void language plpgsql as $$ declare v text[] := '{a,b}'; begin v[case when length(issue_key) = 1 then 1 else 2 end] = 'ok'; end $$;", issueKey, ""},
		{"an SQL function's parameter qualified by the function's name, which a FROM item that reads the table also has", "create function probe_count(issue_key text) returns bigint language sql as $$ select count(*) from issues probe_count where probe_count.issue_key = 'x' $$;",
			issueKey, sameName("public.issues.issue_key", "probe_count(text)")},
		{"a PL/pgSQL parameter qualified by the function's name, which a FROM item that reads the table also has", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues probe_mark where probe_mark.issue_key = 'x'; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a variable qualified by its block's label, which a FROM item that reads the table also has", "create function probe_mark() returns void language plpgsql as $$ <<probe_block>> declare issue_key text := 'x'; begin perform 1 from issues probe_block where probe_block.issue_key = 'x'; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark()")},
		{"a variable qualified by its loop's label, which a FROM item that reads the table also has", "create function probe_mark() returns void language plpgsql as $$ begin <<probe_loop>> for issue_key in 1..2 loop perform 1 from issues probe_loop where probe_loop.issue_key = 1; end loop; end $$;",
			issueKey, sameName("public.issues.issue_key", "probe_mark()")},
		{"a column added to the table under another name, which a rename then gives back", plpgsqlMark,
			"alter table issues rename to probe_interim; alter table probe_interim add column issue_key text; alter table probe_interim rename to issues;", sameName("public.issues.issue_key", "probe_mark(text)")},
		{"control: ADD COLUMN IF NOT EXISTS of a column that the table already has", "create table probe_items (key text, issue_key text); create function probe_open() returns bigint language sql as $$ select count(*) from probe_items where issue_key = 'x' $$;",
			"alter table probe_items add column if not exists issue_key text;", ""},
		{"a column added after CREATE TABLE IF NOT EXISTS of the table, which the previous release creates", issuesTable + plpgsqlMark,
			"create table if not exists issues (key text primary key, title text); " + issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a column added after CREATE TABLE IF NOT EXISTS of the table, which the previous release's migrations do not create", plpgsqlMark,
			"create table if not exists issues (key text primary key, title text); " + issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a column added to the table by its schema's name after a temporary table of its name", issuesTable + plpgsqlMark,
			"create temp table issues (n integer); alter table public.issues add column issue_key text;", sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a column added without a schema after a temporary table of the table's name, which the check counts as the table's", issuesTable + plpgsqlMark,
			"create temp table issues (n integer); " + issueKey, sameName("public.issues.issue_key", "probe_mark(text)")},
		{"control: CREATE TABLE IF NOT EXISTS, with a column of the function's name, of a table that the previous release creates", issuesTable + plpgsqlMark,
			"create table if not exists issues (key text primary key, title text, issue_key text); alter table issues add column note text;", ""},
		{"control: a temporary table of the table's name, with a column of the function's name", issuesTable + plpgsqlMark,
			"create temp table issues (issue_key text); alter table public.issues add column note text;", ""},
		{"a column added again after the previous release drops it", "create table probe_items (key text, issue_key text); alter table probe_items drop column issue_key; create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from probe_items i where i.key = issue_key; end $$;",
			"alter table probe_items add column issue_key text;", sameName("public.probe_items.issue_key", "probe_mark(text)")},
		{"a column added again after the previous release renames it to another name", "create table probe_items (key text, issue_key text); alter table probe_items rename column issue_key to issue_ref; create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from probe_items i where i.key = issue_key; end $$;",
			"alter table probe_items add column issue_key text;", sameName("public.probe_items.issue_key", "probe_mark(text)")},
		{"control: ADD COLUMN IF NOT EXISTS of a column that the previous release gives the table by a rename", "create table probe_items (key text, issue_ref text); alter table probe_items rename column issue_ref to issue_key; create function probe_open() returns bigint language sql as $$ select count(*) from probe_items where issue_key = 'x' $$;",
			"alter table probe_items add column if not exists issue_key text;", ""},
		{"control: ADD COLUMN IF NOT EXISTS of a column of a table that the previous release moves to another schema", "create schema probe_archive; create table probe_items (key text, title text); alter table probe_items set schema probe_archive; create function probe_open() returns bigint language sql as $$ select count(*) from probe_archive.probe_items where title = 'x' $$;",
			"alter table probe_archive.probe_items add column if not exists title text;", ""},
		{"control: the columns of a table that the candidate creates", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from probe_notes n where n.key = issue_key; end $$;",
			"create table probe_notes (key text, issue_key text); alter table probe_notes add column note text;", ""},
		{"a column of a table that the candidate creates under the name of a table that it drops", issuesTable + plpgsqlMark,
			"drop table issues; create table issues (key text primary key, title text, issue_key text);", sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a column of a table that the candidate creates under the name of a table that it renames away", issuesTable + plpgsqlMark,
			"alter table issues rename to probe_old_issues; create table issues (key text primary key, title text, issue_key text);", sameName("public.issues.issue_key", "probe_mark(text)")},
		{"a column of a table that the candidate creates in another schema and moves to the table's name by SET SCHEMA", issuesTable + plpgsqlMark,
			"create schema probe_new; create table probe_new.issues (key text primary key, title text, issue_key text); create schema probe_old; alter table issues set schema probe_old; alter table probe_new.issues set schema public;",
			sameName("public.issues.issue_key", "probe_mark(text)")},
		{"control: a table that the candidate creates under a name that no table of the previous release has", "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from probe_notes n where n.key = issue_key; end $$;",
			"create table probe_notes (key text, issue_key text);", ""},
		{"control: an SQL-standard body, which PostgreSQL resolves when it creates the function", "create function probe_count(issue_key text) returns bigint language sql begin atomic select count(*) from issues where key = issue_key; end;", issueKey, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{probeFunctionPath: tc.function + "\n"}, map[string]string{probeColumnPath: tc.column + "\n"})
			useRecords(t)
			err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil {
					t.Errorf("check = %v, want it to pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want %q", err, tc.want)
			}
		})
	}
}

// functionNameCase is a previous release's function migration, the candidate's migrations by path,
// the texts that the check's error must each hold, and a text it must not hold. With neither, the
// check must pass.
type functionNameCase struct {
	name, previous string
	candidate      map[string]string
	wants          []string
	not            string
}

func runFunctionNameCases(t *testing.T, cases []functionNameCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous := map[string]string{}
			if tc.previous != "" {
				previous[probeFunctionPath] = tc.previous + "\n"
			}
			gitRepository(t, claimsReader, previous, tc.candidate)
			useRecords(t)
			err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
			for _, want := range tc.wants {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("check = %v, want %q", err, want)
				}
			}
			if tc.not != "" && err != nil && strings.Contains(err.Error(), tc.not) {
				t.Errorf("check = %v, want no %q", err, tc.not)
			}
			if len(tc.wants) == 0 && tc.not == "" && err != nil {
				t.Errorf("check = %v, want it to pass", err)
			}
		})
	}
}

// TestTheFunctionNameRuleReadsEachPartOfAFunctionAndTheCatalog holds rows from #19465's tester. Each
// fails when one part of the rule is broken: an assignment's value, the retry of an assignment's
// split, a qualifier that names a FROM item of an outer level, a nearer item of another table, a
// joined item or an UPDATE's target, a column RENAME's old and new names, SET SCHEMA, ADD COLUMN IF
// NOT EXISTS of a new column, DROP COLUMN, and a PL/pgSQL body that does not parse. The row for a
// SET SCHEMA swap whose new table has the old table's columns comes from the review; it fails when
// each column of a table that the candidate creates counts as new, although the table it replaces had it.
func TestTheFunctionNameRuleReadsEachPartOfAFunctionAndTheCatalog(t *testing.T) {
	const mark = "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = issue_key; end $$;"
	const issueKey = "alter table issues add column issue_key text;"
	one := func(sql string) map[string]string { return map[string]string{probeColumnPath: sql + "\n"} }
	refusal := sameName("public.issues.issue_key", "probe_mark(text)")
	runFunctionNameCases(t, []functionNameCase{
		{name: "a parameter in a query in an assignment's value",
			previous:  "create function probe_mark(issue_key text) returns bigint language plpgsql as $$ declare n bigint; begin n := (select count(*) from issues where key = issue_key); return n; end $$;",
			candidate: one(issueKey), wants: []string{refusal}},
		{name: "control: an assignment with = whose target's subscript holds >=",
			previous:  "create function probe_mark(issue_key text) returns void language plpgsql as $$ declare v text[] := '{a,b}'; begin v[case when length(issue_key) >= 1 then 1 else 2 end] = 'ok'; end $$;",
			candidate: one(issueKey)},
		{name: "a qualifier in a subquery that names a FROM item of the level around it",
			previous:  "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues probe_mark where exists (select 1 from claims c where c.issue = probe_mark.issue_key); end $$;",
			candidate: one(issueKey), wants: []string{refusal}},
		{name: "control: a qualifier that a nearer FROM item of another table has",
			previous:  "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues probe_mark where exists (select 1 from claims probe_mark where probe_mark.issue_key = 'x'); end $$;",
			candidate: one(issueKey)},
		{name: "a qualifier that names a joined FROM item",
			previous:  "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from claims c join issues probe_mark on probe_mark.key = c.issue where probe_mark.issue_key = 'x'; end $$;",
			candidate: one(issueKey), wants: []string{refusal}},
		{name: "a qualifier that names an UPDATE's target",
			previous:  "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin update issues probe_mark set title = title where probe_mark.issue_key = 'x'; end $$;",
			candidate: one(issueKey), wants: []string{refusal}},
		{name: "control: a column renamed away in the migration that adds it",
			previous: mark, candidate: one(issueKey + "\nalter table issues rename column issue_key to issue_owner_key;")},
		{name: "a column added under a temporary name and renamed",
			previous: mark, candidate: one("alter table issues add column probe_tmp text;\nalter table issues rename column probe_tmp to issue_key;"), wants: []string{refusal}},
		{name: "control: SET SCHEMA keeps a table's columns",
			previous:  "create table probe_items (key text, issue_key text); create function probe_open() returns bigint language sql as $$ select count(*) from probe_items where issue_key = 'x' $$;",
			candidate: one("create schema probe_s;\nalter table probe_items set schema probe_s;\nalter table probe_s.probe_items add column if not exists issue_key text;"),
			wants:     []string{"cannot classify migration statement: alter table probe_items set schema probe_s;"}, not: "a name that function probe_open() writes"},
		{name: "control: a SET SCHEMA swap whose new table has the columns of the table it replaces",
			previous:  "create table probe_items (key text, title text);\ncreate function probe_open() returns bigint language sql as $$ select count(*) from probe_items where title = 'x' $$;",
			candidate: one("create schema probe_new;\ncreate table probe_new.probe_items (key text, title text);\ncreate schema probe_old;\nalter table probe_items set schema probe_old;\nalter table probe_new.probe_items set schema public;"),
			wants:     []string{"cannot classify migration statement: alter table probe_items set schema probe_old;"}, not: "a name that function probe_open() writes"},
		{name: "ADD COLUMN IF NOT EXISTS of a new column",
			previous: mark, candidate: one("alter table issues add column if not exists issue_key text;"), wants: []string{refusal}},
		{name: "control: a column dropped in the migration that adds it",
			previous: mark, candidate: one(issueKey + "\nalter table issues drop column issue_key;")},
		{name: "a PL/pgSQL body that does not parse",
			previous:  "create function probe_mark() returns void language plpgsql as $$ begin loop $$;",
			candidate: one("alter table issues add column probe_note text;"),
			wants:     []string{unreadFunction("public.issues.probe_note", "probe_mark()", "its body does not parse")}},
	})
}

// TestATemporaryTableOrCreateTableIfNotExistsKeepsTheTablesNewColumns holds #19465's tester's rows
// D1a to D1c: CREATE TABLE IF NOT EXISTS of the table, or a temporary table of its name in the same
// migration or in the one before, hides no column that the candidate then adds to the table.
func TestATemporaryTableOrCreateTableIfNotExistsKeepsTheTablesNewColumns(t *testing.T) {
	const mark = "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = issue_key; end $$;"
	const issueKey = "alter table issues add column issue_key text;"
	const temp = daemon + "/internal/store/migrations/20990101000001_probe_temp.up.sql"
	const column = daemon + "/internal/store/migrations/20990101000002_probe_column.up.sql"
	refusal := sameName("public.issues.issue_key", "probe_mark(text)")
	runFunctionNameCases(t, []functionNameCase{
		{name: "CREATE TABLE IF NOT EXISTS of the table, then the column",
			previous: mark, candidate: map[string]string{probeColumnPath: "create table if not exists issues (key text primary key);\n" + issueKey + "\n"}, wants: []string{refusal}},
		{name: "a temporary table of the table's name, then the column on public's table",
			previous: mark, candidate: map[string]string{probeColumnPath: "create temp table issues (key text);\nalter table public.issues add column issue_key text;\n"}, wants: []string{refusal}},
		{name: "a temporary table of the table's name, then the column in the next migration",
			previous:  mark,
			candidate: map[string]string{temp: "create temp table issues (key text);\n", column: issueKey + "\n"},
			wants:     []string{"adds public.issues.issue_key, a name that function probe_mark(text) writes without a table name"}},
	})
}

// wayBackName is the refusal of a new column c that function writes without a table name, where the
// way back of the previous release's migration probeFunctionPath creates the function again.
func wayBackName(c, function string) string {
	table := c[:strings.LastIndex(c, ".")]
	return probeColumnPath + ": adds " + c + ", a name that function " + function + ", which the way back of 20990101000000_probe_function.up.sql creates again, writes without a table name in a query that reads " + table +
		", so the function reads the new column or fails on an ambiguous name once an operator runs that way back" +
		"\nrecord finding: FUNCTION " + function + " WAY BACK 20990101000000_probe_function.up.sql FOR " + c
}

// TestAFunctionThatAWayBackCreatesAgainRefusesANewColumnWhoseNameItWrites runs check on a previous
// release whose migration's way back, the last paragraph of its header, creates a function again, and a
// candidate that adds a column. The previous release's daemon runs that way back with the candidate's
// columns in place. A PL/pgSQL function that the way back creates is not read until it runs, and an SQL
// function fails the way back, where the function writes the column's name without a table name. The
// refusal has a finding that a record can accept, since the candidate cannot change the previous
// release's way back. A qualified function, and a function in a header paragraph that is not the way
// back, pass. A way back that does not parse stops the check when it names a function, which the check
// then cannot read, and is skipped when it names none.
func TestAFunctionThatAWayBackCreatesAgainRefusesANewColumnWhoseNameItWrites(t *testing.T) {
	const issueKey = "alter table issues add column issue_key text;\n"
	const live = "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = probe_mark.issue_key; end $$;"
	const plpgsql = "create or replace function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = issue_key; end $$;"
	candidate := map[string]string{probeColumnPath: issueKey}
	runFunctionNameCases(t, []functionNameCase{
		{name: "a PL/pgSQL function that the way back creates again",
			previous: "-- Probe.\n--\n-- " + plpgsql + "\n" + live, candidate: candidate,
			wants: []string{wayBackName("public.issues.issue_key", "probe_mark(text)")}},
		{name: "an SQL function that the way back creates again, as the way back of 20261204000400_tree_run does",
			previous: "-- Probe.\n--\n-- begin;\n-- create or replace function probe_witness(issue_key text) returns bigint language sql stable as $$\n--   select count(*) from issues where key = issue_key\n-- $$;\n-- commit;\n" +
				"create function probe_witness(issue_key text) returns bigint language sql stable as $$ select count(*) from issues i where i.key = probe_witness.issue_key $$;",
			candidate: candidate, wants: []string{wayBackName("public.issues.issue_key", "probe_witness(text)")}},
		{name: "control: a qualified function that the way back creates again",
			previous: "-- Probe.\n--\n-- " + strings.Replace(plpgsql, "= issue_key", "= probe_mark.issue_key", 1) + "\n" + live, candidate: candidate},
		{name: "control: a function in a header paragraph that is not the way back",
			previous: "-- " + plpgsql + "\n--\n-- This migration carries no way back.\n" + live, candidate: candidate},
		{name: "a way back that does not parse and names a function",
			previous: "-- Probe.\n--\n-- create function probe_broken( returns void;\ncreate table issues (key text primary key, title text);\n" + live, candidate: candidate,
			wants: []string{"parse the way back of the previous release's migration " + probeFunctionPath + ": syntax error"}},
		{name: "control: a way back that does not parse and names no function",
			previous: "-- Probe.\n--\n-- update issues set title = ;\ncreate table issues (key text primary key, title text);\n" + live, candidate: candidate},
	})
}

// TestAnErrorReadingThePreviousReleasesFunctionsKeepsTheCandidatesOtherRefusals runs check on a
// previous release with a migration that does not parse, so the check cannot read its functions,
// and a candidate whose new migration also refuses for another reason. The check reports both.
func TestAnErrorReadingThePreviousReleasesFunctionsKeepsTheCandidatesOtherRefusals(t *testing.T) {
	const broken = daemon + "/internal/store/migrations/20000101000000_probe_broken.up.sql"
	const doBlock = "do $$ begin end $$;"
	gitRepository(t, claimsReader, map[string]string{broken: "create function (\n"}, map[string]string{probeColumnPath: doBlock + "\nalter table issues add column issue_key text;\n"})
	useRecords(t)
	err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	for _, want := range []string{"parse the previous release's migration " + broken, "cannot classify migration statement: " + doBlock} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("check = %v, want %q", err, want)
		}
	}
}

// TestAFunctionsRefusalNeedsNoReadOfThePreviousDaemonsGoSource runs check on a previous release that
// holds a function and no Go source with SQL, and a candidate that adds a column whose name the
// function writes without a table name. The function's refusal does not depend on the Go source, so
// the check reports it whether or not it can read that source.
func TestAFunctionsRefusalNeedsNoReadOfThePreviousDaemonsGoSource(t *testing.T) {
	const function = "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = issue_key; end $$;"
	gitRepository(t, map[string]string{probeFunctionPath: function + "\n"}, map[string]string{probeColumnPath: "alter table issues add column issue_key text;\n"})
	useRecords(t)
	err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
	if want := sameName("public.issues.issue_key", "probe_mark(text)"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want %q", err, want)
	}
}

// TestANewColumnWhoseNameAFunctionWritesPassesAfterTheAuthorsRemedy runs check on a previous release
// whose function writes issue_key without a table name in a query that reads issues. No record can
// accept a new issues.issue_key column. The author passes the check by naming the column otherwise,
// or by replacing the function, in the candidate, with one that qualifies the name; the replacement
// refuses as before, and a record of it accepts it.
func TestANewColumnWhoseNameAFunctionWritesPassesAfterTheAuthorsRemedy(t *testing.T) {
	const previous = "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = issue_key; end $$;"
	const issueKey = "alter table issues add column issue_key text;"
	const qualified = "create or replace function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = probe_mark.issue_key; end $$;"
	for _, tc := range []struct {
		name, column, finding, want string
	}{
		{"a record of the ALTER TABLE statement does not accept it", issueKey, "ALTER TABLE sha256:" + fileSum(issueKey), sameName("public.issues.issue_key", "probe_mark(text)")},
		{"the column under another name", "alter table issues add column issue_owner_key text;", "", ""},
		{"the function replaced with one that qualifies the name, under a record of the replacement", qualified + "\n" + issueKey, "CREATE FUNCTION sha256:" + fileSum(qualified), ""},
		{"the function replaced after the column is added, under a record of the replacement", issueKey + "\n" + qualified, "CREATE FUNCTION sha256:" + fileSum(qualified), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, claimsReader, map[string]string{probeFunctionPath: previous + "\n"}, map[string]string{probeColumnPath: tc.column + "\n"})
			var records []acceptedMigration
			if tc.finding != "" {
				records = append(records, acceptedMigration{version: 20990101000001, path: probeColumnPath, fileSHA256: fileSum(tc.column + "\n"), previous: []string{commitAt(t, "HEAD~1")},
					findings: []string{tc.finding}, reason: "the probe's audit"})
			}
			useRecords(t, records...)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil {
					t.Errorf("check = %v, want it to pass; output %q", err, out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestAFunctionThatWritesANewColumnsNameRefusesInTheMigrationAfterWhichBothExist runs check on a
// candidate of two new migrations, which PostgreSQL commits one at a time, so that a previous release
// can call a function between them. A column that the first adds refuses there while a function
// writes its name without a table name, also when the second replaces the function with one that
// qualifies the name, and a function that the second creates after the first adds the column refuses
// in the second. A replacement in the first, before the column in the second, passes under a record
// of it. A record of the finding of a body the check cannot read, or of a name whose binding it cannot
// resolve, accepts that refusal.
func TestAFunctionThatWritesANewColumnsNameRefusesInTheMigrationAfterWhichBothExist(t *testing.T) {
	const first = daemon + "/internal/store/migrations/20990101000001_probe_first.up.sql"
	const second = daemon + "/internal/store/migrations/20990101000002_probe_second.up.sql"
	const unqualified = "create function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = issue_key; end $$;"
	const qualified = "create or replace function probe_mark(issue_key text) returns void language plpgsql as $$ begin perform 1 from issues i where i.key = probe_mark.issue_key; end $$;"
	const issueKey = "alter table issues add column issue_key text;"
	const state = "alter table issues add column state text;"
	created := func(sql string) []string { return []string{"CREATE FUNCTION sha256:" + fileSum(sql)} }
	for _, tc := range []struct {
		name, previous, first, second string
		findings                      [2][]string
		want                          string
	}{
		{"the column, then a replacement that qualifies the name in the next migration", unqualified, issueKey, qualified, [2][]string{nil, created(qualified)},
			first + ": adds public.issues.issue_key, a name that function probe_mark(text) writes without a table name in a query that reads public.issues, so the function reads the new column or fails on an ambiguous name, and no record can accept it"},
		{"the column, then a function that writes its name in the next migration", "", issueKey, unqualified, [2][]string{nil, created(unqualified)},
			second + ": creates or replaces function probe_mark(text), which writes the name of public.issues.issue_key, a column that " + first +
				" adds, without a table name in a query that reads public.issues, so the function reads that column or fails on an ambiguous name, and no record can accept it"},
		{"control: a replacement that qualifies the name, then the column in the next migration", unqualified, qualified, issueKey, [2][]string{created(qualified), nil}, ""},
		{"a record of a body the check cannot read", "create function probe_mark(k text) returns void language plpgsql as $$ begin execute 'select 1' using k; end $$;", state, "",
			[2][]string{{"FUNCTION probe_mark(text) UNREAD FOR public.issues.state"}, nil}, ""},
		{"a record of a name whose binding the check cannot resolve", "create function probe_open() returns bigint language sql as $$ select count(*) from issues i where exists (select 1 from claims c where state = 'held') $$;", state, "",
			[2][]string{{"FUNCTION probe_open() UNRESOLVED FOR public.issues.state"}, nil}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := map[string]string{}
			if tc.previous != "" {
				previous[probeFunctionPath] = tc.previous + "\n"
			}
			candidate := map[string]string{first: tc.first + "\n"}
			if tc.second != "" {
				candidate[second] = tc.second + "\n"
			}
			gitRepository(t, claimsReader, previous, candidate)
			var records []acceptedMigration
			for i, path := range []string{first, second} {
				if len(tc.findings[i]) > 0 {
					records = append(records, acceptedMigration{version: 20990101000001 + i, path: path, fileSHA256: fileSum(candidate[path]), previous: []string{commitAt(t, "HEAD~1")},
						findings: tc.findings[i], reason: "the probe's audit"})
				}
			}
			useRecords(t, records...)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil {
					t.Errorf("check = %v, want it to pass; output %q", err, out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestTheShippedFunctionsRefuseANewIssueKeyColumn runs check with every migration of this commit as
// the previous release. selected_claims_mark_issue's parameter issue_key is written without a table
// name in a query that reads issues, so a new issues.issue_key column refuses, as the replay found in
// run 20261231T192912Z-fa1cb53005f5-3caa. The way back of 20261204000400_tree_run creates the old
// step_run_witness again, which writes issue_key the same way, so the column refuses for it too, as the
// replay of #19465's tester found in run 20270101T013258Z-d39305a4bf22-e3b5. #18041's column, which no
// function names, passes: the shipped functions hold no body the check cannot read.
func TestTheShippedFunctionsRefuseANewIssueKeyColumn(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	shipped := map[string]string{}
	for name, content := range claimsReader {
		shipped[name] = content
	}
	for _, m := range all {
		shipped[daemon+"/internal/store/migrations/"+m.Name] = m.SQL
	}
	for _, tc := range []struct{ name, column, want string }{
		{"issues.issue_key", "alter table issues add column issue_key text;", sameName("public.issues.issue_key", "selected_claims_mark_issue(text, bool)")},
		{"issues.issue_key, for the function that the way back of 20261204000400_tree_run creates again", "alter table issues add column issue_key text;",
			"which the way back of 20261204000400_tree_run.up.sql creates again, writes without a table name in a query that reads public.issues"},
		{"control: #18041's column", "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitRepository(t, shipped, map[string]string{probeColumnPath: tc.column + "\n"})
			useRecords(t)
			err := check(io.Discard, "HEAD~1", "HEAD", runStandalone)
			if tc.want == "" {
				if err != nil {
					t.Errorf("check = %v, want it to pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want %q", err, tc.want)
			}
		})
	}
}

// replayOverlayFixture is the previous release's files that the replay's overlay changes, as a tree
// under packages/daemon: testdb's template and its names, and the way-back chain this tree carries.
func replayOverlayFixture(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"internal/testpg/testdb/template.go": "package testdb\n\nimport (\n\t\"fmt\"\n)\n\n" +
			"func (s *Template) prepare(ctx context.Context, templateURL string) error {\n" +
			"\tif err := s.migrate(ctx, templateURL); err != nil {\n\t\treturn fmt.Errorf(\"migrate the template database: %w\", err)\n\t}\n\treturn nil\n}\n\n" +
			"func (s *Template) clone(t testing.TB, borrowed string) string {\n\tclone := borrowed\n\treturn clone\n}\n",
		"internal/testpg/testdb/testdb.go":  "func RandomName(prefix string) (string, error) {\n\treturn prefix + \"_\" + hex.EncodeToString(suffix[:]), nil\n}\n",
		"internal/testrollback/rollback.go": previousWayBackChain(t),
	}
}

// previousWayBackChain is internal/testrollback/rollback.go as this tree has it: the chain of ways back
// that the previous release's tests run, whose Run the overlay changes.
func previousWayBackChain(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile("../../internal/testrollback/rollback.go")
	if err != nil {
		t.Fatalf("read the way-back chain: %v", err)
	}
	return string(source)
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, source := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// previousMigrationsFixture stands in for the previous release's migrations package: its chain holds
// two ways back that copy kept rows back into outbox by outbox's live column list.
const previousMigrationsFixture = `package migrations

type Migration struct {
	Version int
	Name    string
	SQL     string
}

type MigrationWayBack struct {
	Migration
	Block string
}

func WaysBackAbove(version int) ([]MigrationWayBack, error) {
	var chain []MigrationWayBack
	for _, wayBack := range []MigrationWayBack{
		{Migration{Version: 20261224031758, Name: "20261224031758_task_preparation_removed.up.sql"}, "copy outbox from task_branch_rows_removed;"},
		{Migration{Version: 20261224031636, Name: "20261224031636_daemon_task_writes_removed.up.sql"}, "copy outbox from daemon_task_writes_removed;"},
	} {
		if wayBack.Version > version {
			chain = append(chain, wayBack)
		}
	}
	return chain, nil
}
`

// wayBackChainFixture runs testrollback.Run against a stand-in database: the versions it records, the
// columns of outbox, and the columns of the tables the ways back copy into outbox. It logs each block
// it ran by its first line, and a probe of schema_version as "probe <version>". FIXTURE_RUNS runs the
// chain more than once on the one database, and FIXTURE_REMIGRATE rolls one migration forward again
// between the runs. FIXTURE_PROBE_ERROR fails each probe with that error. FIXTURE_PROJECTS holds the
// project keys, separated by commas, so that a key can be empty. FIXTURE_TESTS runs the chain once in
// each of that many subtests, each on a fresh database, and logs their blocks in order.
const wayBackChainFixture = `package testrollback

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var probe = regexp.MustCompile("select from schema_version where version = ([0-9]+)\\) then raise exception '([^']*)'")

type database struct {
	recorded map[int]bool
	outbox   []string
	kept     []string
	ran      []string
}

func (d *database) exec(block string) error {
	if match := probe.FindStringSubmatch(block); match != nil {
		d.ran = append(d.ran, "probe "+match[1])
		if failure := os.Getenv("FIXTURE_PROBE_ERROR"); failure != "" {
			return errors.New(failure)
		}
		version, _ := strconv.Atoi(match[1])
		if !d.recorded[version] {
			return fmt.Errorf("ERROR: %s (SQLSTATE P0001)", match[2])
		}
		return nil
	}
	first, _, _ := strings.Cut(block, "\n")
	d.ran = append(d.ran, first)
	for statement := range strings.SplitSeq(block, ";") {
		fields := strings.Fields(statement)
		switch {
		case len(fields) == 0, fields[0] == "project":
		case fields[0] == "fail":
			return fmt.Errorf("ERROR: %s", strings.Join(fields[1:], " "))
		case fields[0] == "drop":
			column := strings.TrimPrefix(fields[1], "outbox.")
			if !slices.Contains(d.outbox, column) {
				return fmt.Errorf("ERROR: column %q of relation \"outbox\" does not exist (SQLSTATE 42703)", column)
			}
			d.outbox = slices.DeleteFunc(d.outbox, func(c string) bool { return c == column })
		case fields[0] == "delete":
			version, _ := strconv.Atoi(fields[len(fields)-1])
			delete(d.recorded, version)
		case fields[0] == "copy":
			for _, column := range d.outbox {
				if !slices.Contains(d.kept, column) {
					return fmt.Errorf("ERROR: column %q does not exist (SQLSTATE 42703)", column)
				}
			}
		default:
			return fmt.Errorf("ERROR: syntax error at or near %q (SQLSTATE 42601)", fields[0])
		}
	}
	return nil
}

func newDatabase() *database {
	d := &database{recorded: map[int]bool{}, outbox: strings.Split(os.Getenv("FIXTURE_OUTBOX"), ","), kept: strings.Split(os.Getenv("FIXTURE_KEPT"), ",")}
	for _, field := range strings.Fields(os.Getenv("FIXTURE_RECORDED")) {
		version, _ := strconv.Atoi(field)
		d.recorded[version] = true
	}
	return d
}

func TestChain(t *testing.T) {
	d := newDatabase()
	below, _ := strconv.Atoi(os.Getenv("FIXTURE_BELOW"))
	through, _ := strconv.Atoi(os.Getenv("FIXTURE_THROUGH"))
	defer func() {
		ran, _ := json.Marshal(d.ran)
		t.Logf("ran %s", ran)
	}()
	var projects []string
	if keys := os.Getenv("FIXTURE_PROJECTS"); keys != "" {
		projects = strings.Split(keys, ",")
	}
	if tests, _ := strconv.Atoi(os.Getenv("FIXTURE_TESTS")); tests > 0 {
		for test := range tests {
			t.Run(strconv.Itoa(test), func(t *testing.T) {
				fresh := newDatabase()
				defer func() { d.ran = append(d.ran, fresh.ran...) }()
				Run(t, below, through, projects, fresh.exec)
			})
		}
		return
	}
	runs, _ := strconv.Atoi(os.Getenv("FIXTURE_RUNS"))
	for run := range max(runs, 1) {
		if migration := strings.Fields(os.Getenv("FIXTURE_REMIGRATE")); run > 0 && len(migration) == 2 {
			version, _ := strconv.Atoi(migration[0])
			d.recorded[version] = true
			d.outbox = append(d.outbox, migration[1])
		}
		Run(t, below, through, projects, d.exec)
	}
}
`

// TestTheReplayRunsTheCandidatesWaysBackBeforeThePreviousReleasesChain builds internal/testrollback as
// this tree has it, with the replay's overlay, beside a fixture test that runs its chain against a
// stand-in database (wayBackChainFixture). An operator rolls back a database the candidate migrated
// with the candidate's ways back first, so a way back of the previous release that copies outbox by its
// live column list runs after the candidate's ways back have run. The chain asks the database whether
// it records each candidate migration, so a database the candidate never migrated, and the untouched
// run, run the previous release's chain alone. A candidate way back that keeps its schema_version row
// runs once in a test, and again in another test on its own database, and one that deletes its row runs
// again after the migration is rolled forward. A previous way back that still fails after the
// candidate's, a candidate way back that fails, a project key that is no key, and a probe that fails
// for another reason fail the test.
func TestTheReplayRunsTheCandidatesWaysBackBeforeThePreviousReleasesChain(t *testing.T) {
	t.Parallel()
	base, previous := t.TempDir(), t.TempDir()
	tree := filepath.Join(previous, daemon)
	files := replayOverlayFixture(t)
	files["go.mod"] = "module github.com/sjawhar/legion/daemon\n\ngo 1.24\n"
	files["internal/testrollback/chain_test.go"] = wayBackChainFixture
	files["internal/store/migrations/migrations.go"] = previousMigrationsFixture
	files["internal/store/migrations/20261224031636_daemon_task_writes_removed.up.sql"] = "select 1;\n"
	files["internal/store/migrations/20261224031758_task_preparation_removed.up.sql"] = "select 1;\n"
	writeTree(t, tree, files)
	overlay, err := prepareReplayOverlay(base, previous)
	if err != nil {
		t.Fatal(err)
	}
	var environment []string
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "LEGION_ROLLBACK_MIGRATIONS=") && !strings.HasPrefix(variable, "FIXTURE_") {
			environment = append(environment, variable)
		}
	}
	const candidate = "20270101045242_outbox_first_reading.up.sql"
	const newColumn = "drop outbox.first_reading;\ndelete from schema_version where version = 20270101045242;"
	const migratedDatabase = "20261224031636 20261224031758 20270101045242"
	for _, tc := range []struct {
		name, wayBack, recorded, outbox, through, projects, runs, tests, remigrate, probeError, wantFailure string
		migrated                                                                                            bool
		wantRan                                                                                             []string
	}{
		{name: "a clone of the candidate-migrated template", wayBack: newColumn, migrated: true, recorded: migratedDatabase, outbox: "id,kind,first_reading",
			wantRan: []string{"probe 20270101045242", "drop outbox.first_reading;", "copy outbox from task_branch_rows_removed;", "copy outbox from daemon_task_writes_removed;"}},
		{name: "a chain through a version of the previous release", wayBack: newColumn, migrated: true, recorded: migratedDatabase, outbox: "id,kind,first_reading",
			through: "20261224031636", wantRan: []string{"probe 20270101045242", "drop outbox.first_reading;", "copy outbox from daemon_task_writes_removed;"}},
		{name: "a way back for each project", wayBack: "project <PROJECT>;\ndelete from schema_version where version = 20270101045242;", migrated: true,
			recorded: migratedDatabase, outbox: "id,kind",
			projects: "ACME,LEGION", wantRan: []string{"probe 20270101045242", "project ACME;", "project LEGION;", "copy outbox from task_branch_rows_removed;",
				"copy outbox from daemon_task_writes_removed;"}},
		{name: "a database the candidate never migrated", wayBack: newColumn, migrated: true, recorded: "20261224031636 20261224031758", outbox: "id,kind",
			wantRan: []string{"probe 20270101045242", "copy outbox from task_branch_rows_removed;", "copy outbox from daemon_task_writes_removed;"}},
		{name: "the untouched run", wayBack: newColumn, recorded: "20261224031636 20261224031758", outbox: "id,kind",
			wantRan: []string{"copy outbox from task_branch_rows_removed;", "copy outbox from daemon_task_writes_removed;"}},
		{name: "a previous way back that fails on a column the candidate's way back keeps", wayBack: "delete from schema_version where version = 20270101045242;",
			migrated: true, recorded: migratedDatabase, outbox: "id,kind,first_reading",
			wantRan:     []string{"probe 20270101045242", "delete from schema_version where version = 20270101045242;", "copy outbox from task_branch_rows_removed;"},
			wantFailure: `run the way back of 20261224031758_task_preparation_removed.up.sql for project "" after "": ERROR: column "first_reading" does not exist`},
		{name: "a candidate way back that fails", wayBack: "fail the candidate's way back;", migrated: true, recorded: migratedDatabase, outbox: "id,kind",
			wantRan:     []string{"probe 20270101045242", "fail the candidate's way back;"},
			wantFailure: "rollback replay: run the candidate's way back of " + candidate + " before the previous release's: ERROR: the candidate's way back"},
		{name: "a candidate way back that keeps its schema_version row, with the chain run twice", wayBack: "drop outbox.first_reading;", migrated: true,
			recorded: migratedDatabase, outbox: "id,kind,first_reading", runs: "2",
			wantRan: []string{"probe 20270101045242", "drop outbox.first_reading;", "copy outbox from task_branch_rows_removed;",
				"copy outbox from daemon_task_writes_removed;", "copy outbox from task_branch_rows_removed;", "copy outbox from daemon_task_writes_removed;"}},
		{name: "a candidate way back that keeps its schema_version row, in two tests", wayBack: "drop outbox.first_reading;", migrated: true,
			recorded: migratedDatabase, outbox: "id,kind,first_reading", tests: "2",
			wantRan: []string{"probe 20270101045242", "drop outbox.first_reading;", "copy outbox from task_branch_rows_removed;",
				"copy outbox from daemon_task_writes_removed;", "probe 20270101045242", "drop outbox.first_reading;",
				"copy outbox from task_branch_rows_removed;", "copy outbox from daemon_task_writes_removed;"}},
		{name: "a candidate way back that deletes its row, with the migration rolled forward between two chains", wayBack: newColumn, migrated: true,
			recorded: migratedDatabase, outbox: "id,kind,first_reading", runs: "2", remigrate: "20270101045242 first_reading",
			wantRan: []string{"probe 20270101045242", "drop outbox.first_reading;", "copy outbox from task_branch_rows_removed;",
				"copy outbox from daemon_task_writes_removed;", "probe 20270101045242", "drop outbox.first_reading;",
				"copy outbox from task_branch_rows_removed;", "copy outbox from daemon_task_writes_removed;"}},
		{name: "a project key that holds <PROJECT>", wayBack: "project <PROJECT>;\n" + newColumn, migrated: true, recorded: migratedDatabase,
			outbox: "id,kind,first_reading", projects: "<PROJECT>", wantRan: []string{"probe 20270101045242"},
			wantFailure: "rollback replay: the candidate's way back of " + candidate + ` needs a project key, got "<PROJECT>"`},
		{name: "an empty project key", wayBack: "project <PROJECT>;\ndelete from schema_version where version = 20270101045242;", migrated: true,
			recorded: migratedDatabase, outbox: "id,kind", projects: "ACME,", wantRan: []string{"probe 20270101045242"},
			wantFailure: "rollback replay: the candidate's way back of " + candidate + ` needs a project key, got ""`},
		{name: "a probe that fails for another reason", wayBack: newColumn, migrated: true, recorded: migratedDatabase, outbox: "id,kind,first_reading",
			probeError: "ERROR: permission denied for table schema_version (SQLSTATE 42501)", wantRan: []string{"probe 20270101045242"},
			wantFailure: "rollback replay: ask whether the database records " + candidate + ": ERROR: permission denied for table schema_version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			migrationsDir := t.TempDir()
			source := "-- " + candidate + ": a column of outbox the previous release does not know.\n--\n-- " +
				strings.ReplaceAll(tc.wayBack, "\n", "\n-- ") + "\nalter table outbox add column first_reading bigint;\n"
			if err := os.WriteFile(filepath.Join(migrationsDir, candidate), []byte(source), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writeReplayWaysBack(migrationsDir, filepath.Join(tree, "internal/store/migrations")); err != nil {
				t.Fatal(err)
			}
			variables := []string{"GOWORK=off", "CGO_ENABLED=0", "FIXTURE_RECORDED=" + tc.recorded, "FIXTURE_OUTBOX=" + tc.outbox, "FIXTURE_KEPT=id,kind",
				"FIXTURE_BELOW=20261224031635", "FIXTURE_THROUGH=" + tc.through, "FIXTURE_PROJECTS=" + tc.projects, "FIXTURE_RUNS=" + tc.runs,
				"FIXTURE_TESTS=" + tc.tests, "FIXTURE_REMIGRATE=" + tc.remigrate, "FIXTURE_PROBE_ERROR=" + tc.probeError}
			if tc.migrated {
				variables = append(variables, "LEGION_ROLLBACK_MIGRATIONS="+migrationsDir)
			}
			test := exec.Command("go", "test", "-overlay", overlay, "-vet=off", "-count=1", "-v", "-run", "^TestChain$", "./internal/testrollback")
			test.Dir, test.Env = tree, append(slices.Clone(environment), variables...)
			output, runErr := testgo.Output(test)
			logged := regexp.MustCompile(`ran (\[.*\])\n`).FindSubmatch(output)
			if logged == nil {
				t.Fatalf("the fixture logged no blocks: %v\n%s", runErr, output)
			}
			var ran []string
			if err := json.Unmarshal(logged[1], &ran); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(ran, tc.wantRan) {
				t.Errorf("the chain ran %q, want %q\n%s", ran, tc.wantRan, output)
			}
			switch {
			case tc.wantFailure == "" && runErr != nil:
				t.Errorf("the chain failed: %v", runErr)
			case tc.wantFailure != "" && (runErr == nil || !strings.Contains(string(output), tc.wantFailure)):
				t.Errorf("the chain = %v, want it to fail with %q:\n%s", runErr, tc.wantFailure, output)
			}
		})
	}
}

// TestTheReplayWritesTheWayBackOfEachCandidateMigrationThePreviousReleaseLacks writes the way back of
// each candidate migration that the previous release lacks, newest first, and says whether it keeps
// its migration's schema_version row: a way back that deletes only another migration's row keeps its
// own. It leaves out a migration that release has, and one that carries no way back. A candidate
// migration whose header holds no way back and does not say so stops the replay.
func TestTheReplayWritesTheWayBackOfEachCandidateMigrationThePreviousReleaseLacks(t *testing.T) {
	t.Parallel()
	const kept = "20261224031758_task_preparation_removed.up.sql"
	const firstReading = "20270101045242_outbox_first_reading.up.sql"
	const sandbox = "20270101050546_task_launch_sandbox_worktree.up.sql"
	const another = "20270101050600_a_way_back_that_deletes_another_row.up.sql"
	previous, candidate := t.TempDir(), t.TempDir()
	writeTree(t, previous, map[string]string{kept: "-- begin;\n-- select 1;\n-- commit;\nselect 1;\n"})
	writeTree(t, candidate, map[string]string{
		kept: "-- begin;\n-- select 1;\n-- commit;\nselect 1;\n",
		firstReading: "-- An outbox column.\n--\n-- begin;\n-- alter table outbox drop column if exists first_reading;\n" +
			"-- delete from schema_version where version = 20270101045242;\n-- commit;\nalter table outbox add column first_reading bigint;\n",
		"20270101045300_a_migration_with_no_way_back.up.sql": "-- The migration carries no way back.\nselect 1;\n",
		sandbox: "-- begin;\n-- alter table task_agent_launches drop column sandbox_worktree;\n-- commit;\n" +
			"alter table task_agent_launches add column sandbox_worktree text not null default '';\n",
		another: "-- begin;\n-- delete from schema_version where version = 20270101050546;\n-- commit;\nselect 1;\n",
	})
	if err := writeReplayWaysBack(candidate, previous); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(candidate, replayWaysBack))
	if err != nil {
		t.Fatalf("read the candidate's ways back: %v", err)
	}
	type wayBack struct {
		Version     int
		Name, Block string
		KeepsItsRow bool
	}
	var got []wayBack
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []wayBack{
		{20270101050600, another, "begin;\ndelete from schema_version where version = 20270101050546;\ncommit;", true},
		{20270101050546, sandbox, "begin;\nalter table task_agent_launches drop column sandbox_worktree;\ncommit;", true},
		{20270101045242, firstReading, "begin;\nalter table outbox drop column if exists first_reading;\ndelete from schema_version where version = 20270101045242;\ncommit;", false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the candidate's ways back = %+v, want %+v", got, want)
	}
	broken := t.TempDir()
	writeTree(t, broken, map[string]string{firstReading: "-- An outbox column.\nalter table outbox add column first_reading bigint;\n"})
	if err := writeReplayWaysBack(broken, previous); err == nil || !strings.Contains(err.Error(), "read the candidate's way back of "+firstReading) {
		t.Errorf("writeReplayWaysBack with a header that holds no way back = %v, want it to name %s", err, firstReading)
	}
}

// TestTheOverlayStartsThePreviousChainWithTheCandidatesWaysBack changes testrollback.Run as this tree
// has it, so that it runs the candidate's ways back before it reads the previous release's chain. It
// refuses a Run it does not recognize, since the replay would then run the previous release's chain
// alone.
func TestTheOverlayStartsThePreviousChainWithTheCandidatesWaysBack(t *testing.T) {
	t.Parallel()
	chain := previousWayBackChain(t)
	got, err := injectReplayWaysBack(chain)
	if err != nil {
		t.Fatal(err)
	}
	_, run, _ := strings.Cut(got, "\nfunc Run(")
	hook, previous := strings.Index(run, "rollbackReplayWaysBack("), strings.Index(run, "migrations.WaysBackAbove(")
	if strings.Count(got, "rollbackReplayWaysBack(") != 1 || hook < 0 || previous < 0 || hook > previous {
		t.Errorf("injectReplayWaysBack gave no one call of rollbackReplayWaysBack in Run before it reads the previous chain:\n%s", got)
	}
	if _, err := injectReplayWaysBack(strings.Replace(chain, "\tt.Helper()\n", "", 1)); err == nil ||
		err.Error() != "the previous daemon's way-back chain has no recognized testrollback.Run" {
		t.Errorf("injectReplayWaysBack of a Run with no t.Helper() = %v, want its refusal", err)
	}
}
