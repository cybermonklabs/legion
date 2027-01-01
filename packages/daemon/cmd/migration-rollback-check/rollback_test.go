//go:build cgo

package main

import (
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
	"runtime/debug"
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
		{"replaced trigger function", "create or replace function legion_tree_fence() returns trigger language plpgsql as $$ begin return null; end $$;", "cannot classify migration statement: create or replace function legion_tree_fence()"},
		{"function that returns a value", "create function rollback_probe() returns integer language sql as $$ select 1 $$;", "cannot classify migration statement: create function rollback_probe() returns integer"},
		{"procedure", "create procedure rollback_probe() language sql as $$ select 1 $$;", "cannot classify migration statement: create procedure rollback_probe()"},
		{"set of triggers", "create function rollback_probe() returns setof trigger language plpgsql as $$ begin return; end $$;", "cannot classify migration statement: create function rollback_probe() returns setof trigger"},
		{"new trigger function", "create function rollback_probe() returns trigger language plpgsql as $$ begin return null; end $$;", ""},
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

func TestComparePublishedReplayRuns(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	pass := `{"Package":"` + store + `","Test":"TestOldWrite","Action":"pass"}` + "\n"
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
	accepted := `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"rollback replay accepted trigger rollback_probe on public.rollback_probes: the previous release's schema has no public.rollback_probes\n"}` + "\n"
	notProven := func(suffix string) string {
		return `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"Not proven: cmd/legion/worker.go:12:5` + suffix + `\n"}` + "\n"
	}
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
	// test2json indents a test's own continuation line by eight spaces; the daemon's process log
	// starts its line with the date.
	continuedFailure := func(message string) string {
		return `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"    record_test.go:7: operation failed\n"}` + "\n" +
			`{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"        2026/12/30 18:06:14 ERROR ` + message + `\n"}` + "\n" +
			`{"Package":"` + record + `","Test":"TestExistingFailure","Action":"fail"}` + "\n"
	}
	for _, tc := range []struct {
		name, baseline, migrated, wantError, wantOutput string
	}{
		{"identical failure", base, good, "", "not covered: fails on the untouched v41.11.9 schema"},
		{"identical failure with different trace counts", base + traceSummary("12"), good + traceSummary("16"), "", "not covered: fails on the untouched v41.11.9 schema"},
		{"identical failure with catalog acceptances", base, clone + pass + recordClone + recordPass + progress + accepted + failure + packages, "", "not covered: fails on the untouched v41.11.9 schema"},
		{"identical failure with a program the applier cannot prove", base, clone + pass + recordClone + recordPass + progress + notProven(replayNotProven) + failure + packages, "",
			"not covered: fails on the untouched v41.11.9 schema"},
		{"a failure with a line that only starts like the applier's", base, clone + pass + recordClone + recordPass + progress + notProven(", which a test prints") + failure + packages,
			"neither its own output nor a store logger record", ""},
		{"new failure", base, clone + writeFailure + recordClone + recordPass + failure + packages, store + "/TestOldWrite", ""},
		{"a test that fails on the untouched schema and passes after the migrations", pass + recordPass + failure + flaky("fail") + failedStorePackages, good + flaky("pass"), "", ""},
		{"a test that skips on the untouched schema and passes after the migrations", base + flaky("skip"), good + flaky("pass"), "", ""},
		{"a test that passes on the untouched schema and fails after the migrations", base + flaky("pass"), clone + pass + recordClone + recordPass + progress + failure + flaky("fail") + failedStorePackages,
			"previous daemon test failed after the candidate migrations: " + store + "/TestFlakyRead", ""},
		{"changed failure", base, clone + pass + recordClone + recordPass + oldFailure("missing column") + packages, "failure changed", ""},
		{"a failure whose port and duration change", base, clone + pass + recordClone + recordPass + progress + oldFailure("missing relation at 127.0.0.1:40961 in 43.7ms") + packages, "failure changed", ""},
		{"changed timestamped continuation of a failure", pass + recordPass + continuedFailure("relation does not exist") + packages,
			clone + pass + recordClone + recordPass + progress + continuedFailure("permission denied") + packages, "failure changed", ""},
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
			old.databases["legion_record_test_template_0123456789abcdef"], new.databases["legion_record_test_template_fedcba9876543210"] = true, true
			err = compareReplay(&out, "v41.11.9", old, new)
			const excluded = "TestMigrateAppliesNothingASecondTime not covered: asserts no newer migration exists"
			if !strings.Contains(out.String(), excluded) {
				t.Errorf("output did not explain the exact-catalog exclusion: %q", out.String())
			}
			const equivalent = "TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase not covered: exact catalog-equivalence assertion"
			if !strings.Contains(out.String(), equivalent) || !strings.Contains(out.String(), "private database is upgraded only through the old catalog") {
				t.Errorf("output did not explain the exact schema comparison exclusion: %q", out.String())
			}
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Errorf("result = %v, want %q", err, tc.wantError)
			}
			if !strings.Contains(out.String(), tc.wantOutput) {
				t.Errorf("output = %q, want %q", out.String(), tc.wantOutput)
			}
		})
	}
}

func TestAFailureOnBothSchemasDropsOnlyTheRunsOwnNoise(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	const test = "TestOutboxProjectReadsUseTheProjectIndex"
	event := func(pkg, name, action, output string) string {
		line, err := json.Marshal(map[string]string{"Package": pkg, "Test": name, "Action": action, "Output": output})
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n"
	}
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
				stream.WriteString(event(pkg, "TestOldRead", "output", cloneMarker+"\n"))
			}
			stream.WriteString(event(pkg, "TestOldRead", "pass", ""))
		}
		for _, output := range outputs {
			stream.WriteString(output)
		}
		stream.WriteString(event(store, "", "pass", ""))
		stream.WriteString(event(record, "", "fail", ""))
		return stream.String()
	}
	output := func(name string, lines ...string) string {
		var events strings.Builder
		for _, line := range lines {
			line += "\n"
			for len(line) > 1024 {
				events.WriteString(event(record, name, "output", line[:1024]))
				line = line[1024:]
			}
			events.WriteString(event(record, name, "output", line))
		}
		return events.String()
	}
	result := func(name, action string) string {
		return event(record, name, action, "")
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
	// outcomes is the receipt for the counts of the five commit outcome messages, each {untouched,
	// candidate-migrated}, with the C and U that each case writes out in replies: {C on the untouched
	// schema, U on the untouched schema, C on the candidate-migrated schema, U on the
	// candidate-migrated schema}.
	outcomes := func(replies [4]int, counts ...[2]int) string {
		messages := []struct {
			line    int
			message string
		}{{435, read}, {442, lost}, {542, landed}, {546, dropped}, {549, closed}}
		var all [5][2]int
		copy(all[:], counts)
		var lines strings.Builder
		var total [2]int
		for i, message := range messages {
			fmt.Fprintf(&lines, "%s store commit outcome records of commit.go:%d, %s: %d on the untouched schema, %d on the candidate-migrated schema\n",
				record, message.line, message.message, all[i][0], all[i][1])
			total[0] += all[i][0]
			total[1] += all[i][1]
		}
		return fmt.Sprintf("%s store commit outcome records, whose text holds the transaction id and depends on timing: %d on the untouched schema, %d on the candidate-migrated schema\n",
			record, total[0], total[1]) + lines.String() +
			fmt.Sprintf("%s lost commit replies, C proved committed (commit.go:435 and :542) and U unresolved (commit.go:442 less :542 and :546): C %d and U %d on the untouched schema, C %d and U %d on the candidate-migrated schema\n",
				record, replies[0], replies[1], replies[2], replies[3])
	}
	lostDiffer := func(untouched, migrated [2]int, untouchedLines, migratedLines []string) string {
		message := fmt.Sprintf("%s lost commit replies differ after the candidate migrations: C %d and U %d on the untouched schema allow %d to %d committed, C %d and U %d on the candidate-migrated schema allow %d to %d committed",
			record, untouched[0], untouched[1], untouched[0], untouched[0]+untouched[1], migrated[0], migrated[1], migrated[0], migrated[0]+migrated[1])
		for _, line := range slices.Sorted(slices.Values(untouchedLines)) {
			message += "\non the untouched schema: " + line
		}
		for _, line := range slices.Sorted(slices.Values(migratedLines)) {
			message += "\non the candidate-migrated schema: " + line
		}
		return message
	}
	inconsistent := func(counts [4]int, lines ...string) string {
		message := fmt.Sprintf("%s lost commit reply records are inconsistent on the untouched schema: %d of commit.go:442 but %d of commit.go:542, %d of commit.go:546 and %d of commit.go:549",
			record, counts[0], counts[1], counts[2], counts[3])
		for _, line := range slices.Sorted(slices.Values(lines)) {
			message += "\non the untouched schema: " + line
		}
		return message
	}
	const lostOld = "2026/12/31 05:46:25 " + lost + ` transaction=6943 hooks=1 error="conn closed" status_error="read the status of transaction 6943: closed pool"`
	const lostNew = "2026/12/31 01:16:30 " + lost + ` transaction=277488 hooks=1 error="conn closed" status_error="read the status of transaction 277488: failed to connect to ` +
		"`user=postgres database=legion_store_test_128b79f6c045a6cf`" + `: 127.34.122.105:60780 (127.34.122.105): failed to receive message"`
	const readNew = "2026/12/31 01:16:30 " + read + ` transaction=277489 error="conn closed"`
	const slowOld = "2026/12/31 05:46:26 " + lost + ` transaction=6944 hooks=1 error="conn closed" status_error="transaction 6944 is still in progress: context deadline exceeded"`
	const slowNew = "2026/12/31 01:16:32 " + lost + ` transaction=277490 hooks=1 error="conn closed" status_error="transaction 277490 is still in progress: context deadline exceeded"`
	const landedOld = "2026/12/31 05:46:28 " + landed + " transaction=6943 hooks=1"
	const closedOld = "2026/12/31 05:46:28 " + closed + " transaction=6943 hooks=1"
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
			events.WriteString(output(name, lines...) + framed(name, "    --- "+strings.ToUpper(action)+": "+name+" (2.73s)") + finished(name, action, "2.73s"))
		}
		events.WriteString(output(parent, "    fence_reads_test.go:607: the SQL tracer saw 740 statements under a tree scope"))
		events.WriteString(framed(parent, "--- FAIL: "+parent+" (46.97s)") + finished(parent, "fail", "46.97s"))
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
		name, baseline, migrated, wantError, wantOutput, wantCounts, notOutput string
		oldNames, newNames, notCovered                                         []string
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
	const serialization = `WARN tree lock: retrying transaction operation=claims reason=40001`
	const exclusiveCause = needsExclusive + ` cause="tree lock: the transaction needs the exclusive barrier"`
	const changedCause = `WARN tree lock: retrying transaction operation=test reason="issue changed" cause="the row of TEST-1 changed after this transaction read its copy"`
	const otherChangedCause = `WARN tree lock: retrying transaction operation=test reason="issue changed" cause="the row of TEST-2 changed after this transaction read its copy"`
	const notice1 = "INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801"
	const notice2 = "INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801"
	passed := func(name string, lines ...string) string {
		return output(name, lines...) + finished(name, "pass", "0.01s")
	}
	unframed := func(line string) string {
		return event(record, "", "output", line+"\n")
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
			notOutput: record + "/" + test + " not covered",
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
			wantError: lostDiffer([2]int{1, 0}, [2]int{0, 0}, []string{lostOld, landedOld},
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
			wantError:  lostDiffer([2]int{0, 0}, [2]int{1, 0}, nil, []string{readNew}),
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
			baseline: run(false, event(store, "TestOutboxQueues", "output", "2026/12/31 01:00:44 "+notice2+"\n"), event(store, "TestOutboxQueues", "pass", ""),
				passed("TestOutboxQueues"), measured("18.93s", captured)),
			migrated: run(true, event(store, "TestOutboxQueues", "pass", ""), passed("TestOutboxQueues", "2026/12/31 01:14:17 "+notice2), measured("8.82s", captured)),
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
			baseline: run(false, event(record, "", "output", "    rollback replay database legion_record_test_0123456789abcdef\n"),
				measured("18.93s", "    connected to legion_record_test_0123456789abcdef", captured)),
			migrated: run(true, event(record, "", "output", "    rollback replay database legion_record_test_fedcba9876543210\n"),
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
			name:     "a logger record whose timestamp is not a time",
			baseline: run(false, measured("18.93s", "2026/99/99 88:99:99 INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801")),
			migrated: run(true, measured("8.82s", "2026/99/99 88:99:99 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801")),
			wantError: unplaced("untouched", "2026/99/99 88:99:99 INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801") + "\n" +
				unplaced("candidate-migrated", "2026/99/99 88:99:99 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801") + "\n" +
				changed(test, compared("2026/99/99 88:99:99 INFO outbox notice queued row=1 kind=goal-check issue=LEGION-801"), compared("2026/99/99 88:99:99 INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801")),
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
			name:       "the test's own store logger records differ",
			notCovered: []string{test},
			baseline:   run(false, measured("18.93s", captured, "2026/12/31 01:00:44 "+queuedOutside+callers("outbox_project_measure_test.go", "180"))),
			migrated:   run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+queuedOutside+callers("outbox_project_measure_test.go", "181"))),
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 " + queuedOutside + callers("outbox_project_measure_test.go", "180")},
				[]string{"2026/12/31 01:14:17 " + queuedOutside + callers("outbox_project_measure_test.go", "181")}),
		},
		{
			name:       "another test's store logger records differ",
			notCovered: []string{test},
			baseline: run(false, measured("18.93s", captured,
				"2026/12/31 01:00:44 "+queuedOutside+callers("goal_checks_test.go", "142"), "2026/12/31 01:00:45 "+queuedOutside+callers("clear_generation_test.go", "252"))),
			migrated: run(true, measured("8.82s", captured, "2026/12/31 01:14:17 "+queuedOutside+callers("goal_checks_test.go", "146"))),
			wantError: recordsDiffer([]string{"2026/12/31 01:00:44 " + queuedOutside + callers("goal_checks_test.go", "142"), "2026/12/31 01:00:45 " + queuedOutside + callers("clear_generation_test.go", "252")},
				[]string{"2026/12/31 01:14:17 " + queuedOutside + callers("goal_checks_test.go", "146")}),
		},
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
			if tc.notOutput != "" && strings.Contains(out.String(), tc.notOutput) {
				t.Errorf("output = %q\nwant it not to hold %q", out.String(), tc.notOutput)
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
	event := func(pkg, name, action, output string) string {
		line, err := json.Marshal(map[string]string{"Package": pkg, "Test": name, "Action": action, "Output": output})
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n"
	}
	run := func(migrated bool, outputs ...string) string {
		var stream strings.Builder
		for _, pkg := range []string{store, record} {
			if migrated {
				stream.WriteString(event(pkg, "TestOldRead", "output", replayCloneLine+"\n"))
			}
			stream.WriteString(event(pkg, "TestOldRead", "pass", ""))
		}
		stream.WriteString(event(record, test, "output", "    outbox_project_measure_test.go:223: captured 17 outbox cases, want 18\n"))
		stream.WriteString(event(record, test, "output", "--- FAIL: "+test+" (1.00s)\n"))
		for _, output := range outputs {
			stream.WriteString(event(record, test, "output", output))
		}
		stream.WriteString(event(record, test, "fail", ""))
		stream.WriteString(event(store, "", "pass", ""))
		stream.WriteString(event(record, "", "fail", ""))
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

func TestReplayExcludesOnlyTheTwoOldCatalogAssertions(t *testing.T) {
	t.Parallel()
	pattern := regexp.MustCompile(replayTestSkip)
	for name, want := range map[string]bool{
		"TestMigrateAppliesNothingASecondTime":                          true,
		"TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase":      true,
		"TestMigrateAppliesNothingASecondTimeAfterRollback":             false,
		"TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabaseReads": false,
		"TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask":   false,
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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const template = "package testdb\n\nimport (\n\t\"fmt\"\n)\n\n" +
		"func (s *Template) prepare(ctx context.Context, templateURL string) error {\n" +
		"\tif err := s.migrate(ctx, templateURL); err != nil {\n\t\treturn fmt.Errorf(\"migrate the template database: %w\", err)\n\t}\n\treturn nil\n}\n\n" +
		"func (s *Template) clone(t testing.TB, borrowed string) string {\n\tclone := borrowed\n\treturn clone\n}\n"
	const names = "func RandomName(prefix string) (string, error) {\n\treturn prefix + \"_\" + hex.EncodeToString(suffix[:]), nil\n}\n"
	for file, source := range map[string]string{"template.go": template, "testdb.go": names} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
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

// TestTheReplayRefusesARunWhoseHookWroteFewerNamesThanItsMigratedTemplates reads the stream of each
// schema run with testdb's "migrated template <prefix>" lines, and the names file through
// readReplayDatabases. testdb draws <prefix>_template_<16 hex> through RandomName before it prints that
// line, so a run with fewer such names than lines for one prefix lost names on the way: the check says
// UNKNOWN for that prefix and refuses, even when the other package's names fill the file. It prints the
// count of names and of templates on every run.
func TestTheReplayRefusesARunWhoseHookWroteFewerNamesThanItsMigratedTemplates(t *testing.T) {
	t.Parallel()
	const store = "github.com/sjawhar/legion/daemon/internal/store"
	const record = "github.com/sjawhar/legion/daemon/internal/record"
	event := func(pkg, name, action, output string) string {
		line, err := json.Marshal(map[string]string{"Package": pkg, "Test": name, "Action": action, "Output": output})
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n"
	}
	run := func(migrated, templates bool) string {
		var stream strings.Builder
		for _, pkg := range []string{store, record} {
			if templates {
				// testdb prints this line while a test runs, so go test -json gives it to that test, as
				// here for the store package; the record package's line is outside any test.
				test := map[string]string{store: "TestOldRead"}[pkg]
				stream.WriteString(event(pkg, test, "output", "testdb: migrated template legion_"+pkg[strings.LastIndexByte(pkg, '/')+1:]+"_test in 1.2s\n"))
			}
			if migrated {
				stream.WriteString(event(pkg, "TestOldRead", "output", replayCloneLine+"\n"))
			}
			stream.WriteString(event(pkg, "TestOldRead", "pass", ""))
			stream.WriteString(event(pkg, "", "pass", ""))
		}
		return stream.String()
	}
	names := func(store, record, clones int) string {
		var file strings.Builder
		for i := range store {
			fmt.Fprintf(&file, "legion_store_test_template_%016x\n", i)
		}
		for i := range record {
			fmt.Fprintf(&file, "legion_record_test_template_%016x\n", i)
		}
		for i := range clones {
			fmt.Fprintf(&file, "legion_store_test_%016x\n", i)
		}
		return file.String()
	}
	unknown := func(drawn int, pkg, schema string) string {
		return fmt.Sprintf("UNKNOWN: the database hook wrote %d legion_%s_test_template_ names for 1 migrated legion_%s_test templates on the %s schema", drawn, pkg, pkg, schema)
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name                string
		templates           bool
		untouched, migrated string
		wantUnknown         []string
	}{
		{name: "an empty file", templates: true, untouched: "", migrated: names(1, 1, 5),
			wantUnknown: []string{unknown(0, "store", "untouched"), unknown(0, "record", "untouched")}},
		{name: "fewer names than templates", templates: true, untouched: names(1, 1, 5), migrated: names(1, 0, 0),
			wantUnknown: []string{unknown(0, "record", "candidate-migrated")}},
		{name: "one package's names fill the file and the other package's are missing", templates: true, untouched: names(1, 0, 500), migrated: names(1, 1, 0),
			wantUnknown: []string{unknown(0, "record", "untouched")}},
		{name: "one name for each template", templates: true, untouched: names(1, 1, 0), migrated: names(1, 1, 3)},
		{name: "more template names than templates", templates: true, untouched: names(2, 1, 0), migrated: names(1, 3, 2)},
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
			if len(tc.wantUnknown) == 0 && err != nil {
				t.Errorf("compareReplay = %v, want nil", err)
			}
			for _, want := range tc.wantUnknown {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("compareReplay = %v, want it to hold %q", err, want)
				}
			}
			if err != nil && strings.Count(err.Error(), "UNKNOWN: the database hook") != len(tc.wantUnknown) {
				t.Errorf("compareReplay = %v, want exactly %d UNKNOWN lines about the hook", err, len(tc.wantUnknown))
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
// each replayed package. Each prints testdb's migrated-template line for its package. The store binary
// appends its template's name and fifty clone names to its own names file; the record binary appends
// nothing in the first case. The record package's file is judged on its own, before the replay merges
// the packages, so the run says UNKNOWN for it. With both files full, the run reads every name cleanly.
// When each binary also appends a line that testdb.RandomName does not draw, the run returns that
// parse error, though every file holds enough names for its templates.
func TestEachPackageProcessJudgesItsOwnNamesFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		recordNames bool
		malformed   string
		wantError   string
	}{
		{"one package's file is empty, the other's is full", false, "",
			"UNKNOWN: the database hook wrote 0 legion_record_test_template_ names for 1 migrated legion_record_test templates on the untouched schema"},
		{"both packages' files are full", true, "", ""},
		{"both packages' files are full and end with a line that is not a drawn name", true, "rollback replay database outbox_0123456789abcdef",
			`hold "rollback replay database outbox_0123456789abcdef", which testdb.RandomName does not draw`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree, build := t.TempDir(), t.TempDir()
			for _, pkg := range replayPackages {
				short := filepath.Base(pkg)
				if err := os.MkdirAll(filepath.Join(tree, strings.TrimPrefix(pkg, replayModule)), 0o700); err != nil {
					t.Fatal(err)
				}
				script := "#!/bin/sh\n"
				if short == "store" || tc.recordNames {
					script += "printf '%s\\n' legion_" + short + "_test_template_0000000000000000"
					for i := range 50 {
						script += fmt.Sprintf(" legion_%s_test_%016x", short, i+1)
					}
					script += ` >> "$` + replayDatabases + `"` + "\n"
				}
				if tc.malformed != "" {
					script += "printf '%s\\n' '" + tc.malformed + `' >> "$` + replayDatabases + `"` + "\n"
				}
				script += "echo 'testdb: migrated template legion_" + short + "_test in 1.2s'\n" +
					"echo '=== RUN   TestOldRead'\necho '--- PASS: TestOldRead (0.00s)'\necho PASS\n"
				if err := testexec.WriteFile(filepath.Join(build, short+".test"), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			suite, err := runReplayTests(io.Discard, tree, build, "", "", "", 0)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Errorf("runReplayTests = %v, want it to hold %q", err, tc.wantError)
			}
			if want := map[bool]int{false: 51, true: 102}[tc.recordNames]; len(suite.databases) != want {
				t.Errorf("runReplayTests read %d names, want %d", len(suite.databases), want)
			}
		})
	}
}

// TestEachPackageProcessGetsTheApplierEnvironment runs runReplayTests over a stand-in test binary for
// each replayed package that writes the applier's environment it gets: this binary, the candidate
// migrations, how many it must apply, and the harness database's DSN.
func TestEachPackageProcessGetsTheApplierEnvironment(t *testing.T) {
	t.Parallel()
	tree, build := t.TempDir(), t.TempDir()
	for _, pkg := range replayPackages {
		if err := os.MkdirAll(filepath.Join(tree, strings.TrimPrefix(pkg, replayModule)), 0o700); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\nprintf '%s\\n' \"$LEGION_ROLLBACK_APPLIER\" \"$LEGION_ROLLBACK_MIGRATIONS\" \"$LEGION_ROLLBACK_EXPECTED\" \"$" + replayHarnessDSN + "\" > applier.env\necho PASS\n"
		if err := testexec.WriteFile(filepath.Join(build, filepath.Base(pkg)+".test"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = runReplayTests(io.Discard, tree, build, "/applier", "/candidate/migrations", "postgres://harness/legion_rollback_harness", 3)
	for _, pkg := range replayPackages {
		got, err := os.ReadFile(filepath.Join(tree, strings.TrimPrefix(pkg, replayModule), "applier.env"))
		if err != nil {
			t.Fatalf("the stand-in test binary of %s wrote no environment: %v", pkg, err)
		}
		if want := "/applier\n/candidate/migrations\n3\npostgres://harness/legion_rollback_harness\n"; string(got) != want {
			t.Errorf("the test process of %s got the applier environment %q, want %q", pkg, got, want)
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

// claimsModule is claimsReader's statement, sent by a store function, with the daemon's go.mod and a
// main package that imports the store, which the replay reads first to find the packages the
// previous release ships.
var claimsModule = map[string]string{daemon + "/store/claims.go": "package store\n\n" + sinkImports +
	"\nconst read = `select token from claims where token = $1`\n\nfunc claim(ctx context.Context, tx pgx.Tx, token int) { _ = tx.QueryRow(ctx, read, token) }\n",
	daemon + "/go.mod":            "module github.com/sjawhar/legion/daemon\n\ngo 1.25\n",
	daemon + "/cmd/older/main.go": "package main\n\nimport _ \"github.com/sjawhar/legion/daemon/store\"\n\nfunc main() {}\n"}

const cloneMarker = "    rollback_replay.go:6: " + replayClone

const recordedProbe = daemon + "/internal/store/migrations/20990101000000_probe.up.sql"

const probeSQL = "create table probe (claim_token text primary key references claims (token) on delete cascade);\n" +
	"create trigger probe_fence after insert on probe for each row execute function probe_fence();\n"

var acceptedProbeRefusals = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^migration ` + regexp.QuoteMeta(recordedProbe) +
		`: trigger probe_fence on public\.probe: requires PostgreSQL replay to check the previous schema: create trigger probe_fence .*\nrecord finding: ` + regexp.QuoteMeta(probeTriggerFinding) +
		`\naccepted by record: the probe's audit$`),
	regexp.MustCompile(`(?m)^migration ` + regexp.QuoteMeta(recordedProbe+": public.probe adds a FOREIGN KEY referencing public.claims: "+
		"requires PostgreSQL replay to check the previous schema and the previous release's writes: create table probe ") + `.*\nrecord finding: ` + regexp.QuoteMeta(probeForeignKeyFinding) +
		`\naccepted by record: the probe's audit$`),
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

// taskwayRecord is the record that accepted.go held for 20261230032324_taskway_runs_and_turn_ends
// until a release shipped that migration. Its path, SHA-256 and six findings are those of the
// migration as this commit embeds it.
var taskwayRecord = acceptedMigration{
	version:    20261230032324,
	path:       daemon + "/internal/store/migrations/20261230032324_taskway_runs_and_turn_ends.up.sql",
	fileSHA256: "21da329194fda9fb105f896f6c7ae3f117a5ab0db3d6d4a489bc3a9ef83bf70a",
	findings: []string{
		"CREATE TRIGGER taskway_runs_tree_fence ON public.taskway_runs",
		"CREATE TRIGGER taskway_runs_truncate_fence ON public.taskway_runs",
		"CREATE TRIGGER taskway_turn_ends_tree_fence ON public.taskway_turn_ends",
		"CREATE TRIGGER taskway_turn_ends_truncate_fence ON public.taskway_turn_ends",
		"FOREIGN KEY public.taskway_runs REFERENCES public.claims (token)",
		"FOREIGN KEY public.taskway_turn_ends REFERENCES public.claims (token)",
	},
	reason: "the taskway migration's audit",
}

// recordMismatches lists each way record differs from the migration of its version that all holds.
func recordMismatches(all []migrations.Migration, record acceptedMigration) []string {
	i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == record.version })
	if i < 0 {
		return []string{fmt.Sprintf("record %d names a version this commit does not embed", record.version)}
	}
	var problems []string
	if path := daemon + "/internal/store/migrations/" + all[i].Name; path != record.path {
		problems = append(problems, fmt.Sprintf("record %d names %s, want %s", record.version, record.path, path))
	}
	if sum := fileSum(all[i].SQL); sum != record.fileSHA256 {
		problems = append(problems, fmt.Sprintf("record %d holds SHA-256 %s, want %s, the SHA-256 of %s at this commit", record.version, record.fileSHA256, sum, all[i].Name))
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
	for _, want := range []string{"trigger probe_fence on public.probe: requires PostgreSQL replay", "public.probe adds a FOREIGN KEY referencing public.claims"} {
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
	gitRepository(t, claimsModule, map[string]string{recordedProbe: probeSQL})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	var out strings.Builder
	if err := check(&out, "HEAD~1", "HEAD", false); err != nil {
		t.Errorf("check = %v, want the record to accept every refusal of %s", err, recordedProbe)
	}
	for _, accepted := range acceptedProbeRefusals {
		if !accepted.MatchString(out.String()) {
			t.Errorf("output = %q, want a match for %q", out.String(), accepted)
		}
	}
	t.Setenv("LEGION_TEST_PG_DSN", "")
	const replay = "rollback replay requires an isolated PostgreSQL server"
	if err := check(io.Discard, "HEAD~1", "HEAD", true); err == nil || !strings.Contains(err.Error(), replay) {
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
	err := check(&out, "HEAD~1", "HEAD", false)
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
	err := check(&out, "HEAD~1", "HEAD", false)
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
	if err := check(io.Discard, "HEAD~1", "HEAD", false); err != nil {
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
	if err := check(io.Discard, "HEAD~1", "HEAD", false); err != nil {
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
	err := check(&out, "HEAD~2", "HEAD", false)
	assertProbeRefused(t, out.String(), err)
	if want := "record 20990101000000 does not accept " + recordedProbe + " against previous commit " + commitAt(t, "HEAD~2") + ": its audit read only " + audited; !strings.Contains(out.String(), want) {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if err := check(io.Discard, "HEAD~1", "HEAD", false); err != nil {
		t.Errorf("check against the audited commit = %v, want it to pass", err)
	}
}

// TestEachShippedRecordMatchesItsMigrationAtThisCommit reads the migration each compiled-in record
// names from the migrations this commit embeds: its path and SHA-256 are the record's. accepted.go may
// hold no record, so the test also compares taskwayRecord, which matches, and that record with another
// version, path or SHA-256, which the comparison must each refuse.
func TestEachShippedRecordMatchesItsMigrationAtThisCommit(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled-in records: %d", len(acceptedMigrations))
	for _, record := range acceptedMigrations {
		for _, problem := range recordMismatches(all, record) {
			t.Error(problem)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*acceptedMigration)
		want   string
	}{
		{"the taskway record", func(*acceptedMigration) {}, ""},
		{"another version", func(r *acceptedMigration) { r.version = 20990101000000 }, "record 20990101000000 names a version this commit does not embed"},
		{"another path", func(r *acceptedMigration) { r.path = recordedProbe }, "record 20261230032324 names " + recordedProbe + ", want "},
		{"another SHA-256", func(r *acceptedMigration) { r.fileSHA256 = fileSum(probeSQL) }, "record 20261230032324 holds SHA-256 " + fileSum(probeSQL) + ", want "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := taskwayRecord
			tc.change(&record)
			problems := recordMismatches(all, record)
			if tc.want == "" && len(problems) > 0 || tc.want != "" && (len(problems) != 1 || !strings.HasPrefix(problems[0], tc.want)) {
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
			"trigger probe_audit on public.probe: requires PostgreSQL replay"},
		{"the listed trigger name on another table", "create trigger probe_fence after insert on probe_copy for each row execute function probe_fence();\n",
			"trigger probe_fence on public.probe_copy: requires PostgreSQL replay"},
		{"the listed trigger a second time", "create trigger probe_fence after insert on probe for each row execute function probe_fence();\n",
			"trigger probe_fence on public.probe: requires PostgreSQL replay to check the previous schema: create trigger probe_fence after insert on probe for"},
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
			err := check(io.Discard, "HEAD~1", "HEAD", false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
		})
	}
}

// TestEachShippedRecordAcceptsEachOfItsFindingsOnce runs check, with -replay, on a candidate that adds
// a record's migration as this commit embeds it, with that record alone and a previous commit whose
// daemon reads claims. The check goes on to the replay, and the catalog it hands the replay gives the
// record's reason to each finding the record lists, once each: the replay judges them and prints a
// refusal of one with that reason in place of failing. The test runs for each compiled-in record and
// for taskwayRecord, whose six findings are the taskway migration's four triggers and two foreign
// keys, so it still runs a record while accepted.go holds none.
func TestEachShippedRecordAcceptsEachOfItsFindingsOnce(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, record acceptedMigration) {
		i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == record.version })
		if i < 0 {
			t.Fatalf("record %d names a version this commit does not embed", record.version)
		}
		gitRepository(t, claimsModule, map[string]string{record.path: all[i].SQL})
		record.previous = []string{commitAt(t, "HEAD~1")}
		useRecords(t, record)
		var handed *replayCatalog
		replay := runReplay
		t.Cleanup(func() { runReplay = replay })
		runReplay = func(_ io.Writer, _, _, _ string, _ int, catalog replayCatalog) error {
			handed = &catalog
			return nil
		}
		if err := check(io.Discard, "HEAD~1", "HEAD", true); err != nil || handed == nil {
			t.Fatalf("check -replay = %v (replay reached: %v), want it to reach the replay", err, handed != nil)
		}
		var findings []string
		for _, trigger := range handed.Triggers {
			if trigger.Record == record.reason {
				findings = append(findings, trigger.finding())
			}
		}
		for _, fk := range handed.ForeignKeys {
			if fk.Record == record.reason {
				findings = append(findings, fk.finding())
			}
		}
		slices.Sort(findings)
		if want := slices.Sorted(slices.Values(record.findings)); !slices.Equal(findings, want) {
			t.Errorf("checks the replay gets with the record's reason = %q, want each finding the record lists once %q", findings, want)
		}
	}
	t.Logf("compiled-in records: %d", len(acceptedMigrations))
	for _, record := range acceptedMigrations {
		t.Run(fmt.Sprintf("compiled-in record %d", record.version), func(t *testing.T) { run(t, record) })
	}
	t.Run("taskwayRecord", func(t *testing.T) { run(t, taskwayRecord) })
}

// TestARecordDoesNotAcceptItsBytesUnderAnotherName runs check on a candidate that adds the recorded
// migration and a copy of its bytes under another name: the record accepts only the file it names.
func TestARecordDoesNotAcceptItsBytesUnderAnotherName(t *testing.T) {
	const copied = daemon + "/internal/store/migrations/20990101000002_probe_copy.up.sql"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL, copied: probeSQL})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	err := check(io.Discard, "HEAD~1", "HEAD", false)
	for _, want := range []string{"migration " + copied + ": trigger probe_fence on public.probe: requires PostgreSQL replay", copied + ": public.probe adds a FOREIGN KEY"} {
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
			useRecords(t, probeRecord(probeSQL))
			err := checkRecords(io.Discard, "HEAD", tc.release)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkRecords = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestASecondMigrationsClassificationRefusalStillStopsTheCheck runs check on a candidate that adds the
// recorded migration and a second migration whose trigger draws a refusal of its own.
// The record accepts only the recorded file's findings, and the second file's refusal fails the check.
func TestASecondMigrationsClassificationRefusalStillStopsTheCheck(t *testing.T) {
	const second = daemon + "/internal/store/migrations/20990101000001_probe_fence.up.sql"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL,
		second: "create trigger probe_second_fence after insert on probe for each row execute function probe_fence();\n"})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", false)
	if want := "migration " + second + ": trigger probe_second_fence on public.probe: requires PostgreSQL replay"; err == nil || !strings.Contains(err.Error(), want) {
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
func TestARecordDoesNotAcceptItsOwnFilesIndexRefusal(t *testing.T) {
	sql := probeSQL + "create index probe_claim on probe (claim_token);\n"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: sql})
	useRecords(t, probeRecord(sql, commitAt(t, "HEAD~1")))
	var out strings.Builder
	err := check(&out, "HEAD~1", "HEAD", false)
	if want := "requires PostgreSQL replay to prove column bounds in the previous release"; err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "probe_claim") {
		t.Errorf("check = %v, want the index refusal of probe_claim %q", err, want)
	}
	if got := strings.Count(out.String(), "\naccepted by record: the probe's audit\n"); got != 2 {
		t.Errorf("accepted findings = %d, want 2; output %q", got, out.String())
	}
}

// TestARecordWhoseFileIsNotNewDoesNotFailTheCheck runs check on a candidate that adds another
// migration and holds the recorded file, which the previous commit already has, as after the release
// that ships the recorded migration. The record is not stale, and the check passes.
func TestARecordWhoseFileIsNotNewDoesNotFailTheCheck(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL},
		map[string]string{daemon + "/internal/store/migrations/20990101000001_probe_note.up.sql": "create table probe_note (note text);\n"})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	if err := check(io.Discard, "HEAD~1", "HEAD", false); err != nil {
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
	err := check(io.Discard, "HEAD~1", "HEAD", false)
	if want := "trigger probe_fence on public.probe_copy: requires PostgreSQL replay"; err == nil || !strings.Contains(err.Error(), want) {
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
	err := check(io.Discard, "HEAD~1", "HEAD", false)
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

// taskFenceSQL is #18058's 20261231045510_task_fence_triggers.up.sql at d23f2d3e, byte for byte
// (SHA-256 92465a39db2f165c6b7b45df978eb1e7acdd12542b33722f6eeb819361e6ace3): a SET and a DO
// block that the classifier refuses, neither a CREATE TRIGGER.
const taskFenceSQL = `-- 20261231045510_task_fence_triggers.up.sql — the fence triggers of the task workflow tables, made where they are missing.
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
-- delete from schema_version where version = 20261231045510;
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

const taskFencePath = daemon + "/internal/store/migrations/20261231045510_task_fence_triggers.up.sql"

// The findings of taskFenceSQL's two statements: each statement's kind and the SHA-256 of its text,
// computed outside the checker. The SET's text starts at the file's first byte, header included.
const (
	taskFenceSetFinding = "SET sha256:e3d0c99064ace3572c071f93469fa53a35651fea9f51efa8366cfa062d616681"
	taskFenceDoFinding  = "DO sha256:77064bd18b5c5fac6ab77152a1fdfca5d01542981ffca0aefc25affb5c1eb47d"
)

const taskFenceDo = "do $fence$"

func taskFenceRecord(sql string, previous ...string) acceptedMigration {
	return acceptedMigration{version: 20261231045510, path: taskFencePath, fileSHA256: fileSum(sql), previous: previous,
		findings: []string{taskFenceSetFinding, taskFenceDoFinding}, reason: "the task fence audit"}
}

// TestEachRefusedStatementPrintsItsRecordFinding runs check on #18058's task fence migration with no
// record. Both statements refuse, and each refusal prints the finding a record lists to accept it.
func TestEachRefusedStatementPrintsItsRecordFinding(t *testing.T) {
	if got := fileSum(taskFenceSQL); got != "92465a39db2f165c6b7b45df978eb1e7acdd12542b33722f6eeb819361e6ace3" {
		t.Fatalf("taskFenceSQL has SHA-256 %s, not #18058's file", got)
	}
	gitRepository(t, claimsReader, map[string]string{taskFencePath: taskFenceSQL})
	useRecords(t)
	err := check(io.Discard, "HEAD~1", "HEAD", false)
	for _, want := range []string{
		"cannot classify migration statement: -- 20261231045510_task_fence_triggers.up.sql",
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
	if err := check(&out, "HEAD~1", "HEAD", false); err != nil {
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
			err := check(&out, "HEAD~1", "HEAD", false)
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
// of each kind. A SET or RESET ends with its migration, whose session ends with DISCARD ALL, so
// neither reaches a later migration. A DO block can. A CREATE TRIGGER, which the replay judges, and a
// new trigger function refuse nothing here and change no type or operator, so neither reaches a later
// migration either.
func TestOnlyARefusedStatementThatCanOutlastItsMigrationReachesTheNext(t *testing.T) {
	t.Parallel()
	const do = "do $$ begin end $$;"
	for sql, want := range map[string]string{
		"set local lock_timeout = '1s';": "",
		"reset search_path;":             "",
		do:                               "the refused statement DO sha256:" + fileSum(do),
	} {
		result, err := classifyMigration(sql, "")
		if err == nil {
			t.Errorf("classifyMigration(%q) = nil, want a refusal", sql)
		}
		if result.lasting != want {
			t.Errorf("classifyMigration(%q).lasting = %q, want %q", sql, result.lasting, want)
		}
	}
	for _, sql := range []string{
		"create trigger probe_fence after insert on probe for each row execute function probe_fence();",
		"create function probe_fence() returns trigger language plpgsql as $$ begin return null; end $$;",
	} {
		result, err := classifyMigration(sql, "")
		if err != nil || result.lasting != "" {
			t.Errorf("classifyMigration(%q) = %v with lasting %q, want no refusal and nothing lasting", sql, err, result.lasting)
		}
	}
}

// TestALastingRefusalOfOneMigrationRefusesALaterMigrationsCheck runs check on a candidate whose first
// new migration holds a statement that a record accepts and whose second adds a CHECKed column. After
// a DO block #18041's CHECK refuses, also when git lists the second migration first, and asks for a
// record of its own: a record of the second migration that lists its ALTER TABLE statement's finding
// accepts it. A CHECK the evaluator reads as false for its default stays refused with no finding,
// also under that record of its exact file. After a SET, which ends with its migration, #18041's
// CHECK passes.
func TestALastingRefusalOfOneMigrationRefusesALaterMigrationsCheck(t *testing.T) {
	const first = daemon + "/internal/store/migrations/20990101000000_probe_first.up.sql"
	const second = daemon + "/internal/store/migrations/20990101000001_probe_links_seq.up.sql"
	const addColumn = "alter table issues add column links_seq bigint not null default 0 check (links_seq >= 0);"
	const addFalse = "alter table issues add column links_seq bigint not null default -1 check (links_seq >= 0);"
	const do = "do $$ begin end $$;"
	doFinding := "DO sha256:" + fileSum(do)
	refused := func(alter string) string {
		return second + ": adds a CHECK constraint to public.issues.links_seq after the refused statement " + doFinding + " in " + first +
			", which can change how PostgreSQL reads the CHECK\nrecord finding: ALTER TABLE sha256:" + fileSum(alter)
	}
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
			err := check(&out, "HEAD~1", "HEAD", false)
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
	err := check(&out, "HEAD~1", "HEAD", false)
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
	err := check(io.Discard, "HEAD~1", "HEAD", false)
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
			err := check(&out, "HEAD~1", "HEAD", false)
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
			err := check(&out, "HEAD~1", "HEAD", false)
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
			err := check(&out, "HEAD~1", "HEAD", false)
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
func TestARecordAcceptsACheckOnAnIdentityOrGeneratedColumnByItsStatementsFinding(t *testing.T) {
	const identity = "alter table issues add column links_seq bigint generated by default as identity (minvalue -1 start with 1) check (links_seq >= 0);"
	const restart = "alter table issues alter column links_seq restart with -1;"
	const setGenerated = "alter table issues alter column links_seq set generated always;"
	for _, tc := range []struct {
		name, sql, want string
		listed          int // the number of statements, from the first, whose findings the record lists; 0 for each
	}{
		{"identity column", identity, "", 0},
		{"required identity column", "alter table issues add column links_seq bigint not null generated by default as identity check (links_seq >= 0);", "", 0},
		{"stored generated column", "alter table issues add column links_seq bigint generated always as (1) stored check (links_seq >= 0);", "", 0},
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
			err := check(&out, "HEAD~1", "HEAD", false)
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
		// A type in pg_temp is the only one PostgreSQL finds before pg_catalog's, and when the migration's
		// session ends, PostgreSQL drops it with each column of that type, so no previous daemon inserts
		// into such a column.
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
			err := check(&out, "HEAD~1", "HEAD", false)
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
	if err := check(io.Discard, "HEAD~1", "HEAD", false); err != nil {
		t.Fatalf("check = %v, want it to pass", err)
	}
	t.Setenv("LEGION_TEST_PG_DSN", "")
	if err, want := check(io.Discard, "HEAD~1", "HEAD", true), "rollback replay requires an isolated PostgreSQL server"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check -replay = %v, want it to reach the replay, which stops with %q", err, want)
	}
}

// taskwayVersion is 20261230032324_taskway_runs_and_turn_ends, the first migration on main whose
// triggers and foreign keys the release check had to judge.
const taskwayVersion = 20261230032324

// taskwayMigration reads that migration from the daemon's own migrations, so the tests judge the
// statements the release replays.
func taskwayMigration(t *testing.T) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if migration.Version == taskwayVersion {
			return migration.SQL
		}
	}
	t.Fatalf("the daemon's migrations have no migration %d", taskwayVersion)
	return ""
}

func TestTriggersCarryPreviousTableChecksIntoReplay(t *testing.T) {
	t.Parallel()
	const table = "create table rollback_probes (id bigint primary key);"
	const function = "create function rollback_probe() returns trigger language plpgsql as $$ begin return null; end $$;"
	const trigger = "create trigger rollback_probe after insert or update or delete on rollback_probes\n  for each row execute function rollback_probe();"
	const existing = "create trigger claims_probe before truncate on public.claims for each statement execute function rollback_probe();"
	result, err := classifyMigration(table+"\n"+function+"\n"+trigger+"\n"+existing, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []triggerCheck{
		{SQL: trigger, Name: "rollback_probe", Table: "rollback_probes"},
		{SQL: existing, Name: "claims_probe", Schema: "public", Table: "claims"},
	}
	if !reflect.DeepEqual(result.triggers, want) || len(result.changes) != 0 || len(result.foreignKeys) != 0 {
		t.Fatalf("migration = %+v, want only trigger checks %+v", result, want)
	}
}

func TestNewTableForeignKeysCarryParentChecksIntoReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sql  string
		want []foreignKeyCheck
	}{
		{"inline reference", "create table claim_notes (token text references claims(token) on delete cascade);",
			[]foreignKeyCheck{{Table: "claim_notes", ParentTable: "claims", ParentColumns: []string{"token"}}}},
		{"table constraint on a qualified parent", "create table claim_notes (token text, foreign key (token) references public.claims(token));",
			[]foreignKeyCheck{{Table: "claim_notes", ParentSchema: "public", ParentTable: "claims", ParentColumns: []string{"token"}}}},
		{"reference to the parent's primary key", "create table archive.claim_notes (token text references claims);",
			[]foreignKeyCheck{{Schema: "archive", Table: "claim_notes", ParentTable: "claims"}}},
		{"self reference", "create table claim_notes (id bigint primary key, parent bigint references claim_notes(id));",
			[]foreignKeyCheck{{Table: "claim_notes", ParentTable: "claim_notes", ParentColumns: []string{"id"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classifyMigration(tc.sql, "")
			if err != nil {
				t.Fatal(err)
			}
			for i := range tc.want {
				tc.want[i].SQL = tc.sql
			}
			if !reflect.DeepEqual(result.foreignKeys, tc.want) || len(result.changes) != 0 {
				t.Fatalf("migration = %+v, want only foreign key checks %+v", result, tc.want)
			}
		})
	}
}

func TestPreviousWritesNameEachTableAndColumnTheReleaseChanges(t *testing.T) {
	t.Parallel()
	sources := map[string]string{
		"store/writes.go": "package store\n" + sinkImports +
			"const forget = `delete from claims where token = $1`\n" +
			"const empty = `truncate table archive.records, inbox`\n" +
			"const fold = `merge into audit a using inbox i on a.event = i.delivery when matched then delete`\n" +
			"const mark = `update claims set message_mark_at = $2, state = $3 where token = $1`\n" +
			"const save = `insert into inbox (delivery) values ($1) on conflict (delivery) do update set received = now()`\n" +
			"const drain = `with gone as (delete from outbox where id = $1 returning id) select id from gone`\n" +
			"const read = `select token from claims where state = 'ready'`\n" +
			"func write(ctx context.Context, tx pgx.Tx) {\n\tfor _, sql := range []string{forget, empty, fold, mark, save, drain, read} {\n\t\t_, _ = tx.Exec(ctx, sql)\n\t}\n}\n",
		"store/writes_test.go": "package store\nconst reset = `delete from project_pauses`\n",
	}
	use, err := previousUse(sources)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, write := range use.Writes {
		if !regexp.MustCompile(`^store/writes\.go:[0-9]+:[0-9]+$`).MatchString(write.At) {
			t.Errorf("write %+v does not name its file:line:column", write)
		}
		got = append(got, write.description())
	}
	want := []string{
		"DELETE on public.claims",
		"TRUNCATE on archive.records",
		"TRUNCATE on public.inbox",
		"MERGE on public.audit",
		"UPDATE of public.claims.message_mark_at",
		"UPDATE of public.claims.state",
		"UPDATE of public.inbox.received",
		"DELETE on public.outbox",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("previous writes = %q, want %q", got, want)
	}
}

func TestReplayRefusesATriggerOnATableThePreviousReleaseHas(t *testing.T) {
	t.Parallel()
	trigger := triggerCheck{Migration: "m.up.sql", SQL: "create trigger claims_probe after delete on claims for each row execute function rollback_probe();", Name: "claims_probe", Table: "claims"}
	_, err := judgeTrigger(trigger, newTableFacts{Exists: true})
	if err == nil || !strings.Contains(err.Error(), "trigger claims_probe on public.claims") || !strings.Contains(err.Error(), "previous release has public.claims") || !strings.Contains(err.Error(), trigger.SQL) {
		t.Fatalf("refusal = %v, want one naming the trigger, the table and the statement", err)
	}
	trigger.Name, trigger.Table = "rollback_probe", "rollback_probes"
	accepted, err := judgeTrigger(trigger, newTableFacts{})
	if err != nil || !strings.HasPrefix(accepted, replayAccepted) || !strings.Contains(accepted, "trigger rollback_probe on public.rollback_probes") {
		t.Fatalf("judgement = %q, %v, want an acceptance naming the trigger", accepted, err)
	}
}

func TestReplayJudgesANewTableForeignKeyByThePreviousWritesOfItsParent(t *testing.T) {
	t.Parallel()
	fk := foreignKeyCheck{Migration: "m.up.sql", SQL: "create table taskway_runs (claim_token text primary key references claims (token) on delete cascade);",
		Table: "taskway_runs", ParentTable: "claims", ParentColumns: []string{"token"}}
	claims := parentFacts{Exists: true, Schema: "public", Table: "claims", Columns: []string{"token"}}
	mark := previousWrite{Schema: "public", Table: "claims", Kind: "UPDATE", Column: "message_mark_at", At: "store/wake.go:84:21"}
	write := func(table, kind, column string) previousWrite {
		return previousWrite{Schema: "public", Table: table, Kind: kind, Column: column, At: "store/write.go:7:9"}
	}
	withSources := func(sources ...cascadeSource) parentFacts {
		facts := claims
		facts.Sources = sources
		return facts
	}
	for _, tc := range []struct {
		name        string
		childExists bool
		parent      parentFacts
		writes      []previousWrite
		want        string
	}{
		{"previous release only updates other columns", false, claims, []previousWrite{mark}, ""},
		{"new parent", false, parentFacts{}, []previousWrite{write("claims", "DELETE", "")}, ""},
		{"previous release has the new table", true, claims, nil, "previous release has public.taskway_runs"},
		{"delete from the parent", false, claims, []previousWrite{mark, write("claims", "DELETE", "")}, "DELETE on public.claims at store/write.go:7:9"},
		{"truncate of the parent", false, claims, []previousWrite{write("claims", "TRUNCATE", "")}, "TRUNCATE on public.claims at store/write.go:7:9"},
		{"merge into the parent", false, claims, []previousWrite{write("claims", "MERGE", "")}, "MERGE on public.claims at store/write.go:7:9"},
		{"update of a referenced column", false, claims, []previousWrite{write("claims", "UPDATE", "token")}, "UPDATE of public.claims.token at store/write.go:7:9"},
		{"two-step cascade", false, withSources(cascadeSource{Schema: "public", Table: "issues", Cascades: true}),
			[]previousWrite{write("issues", "DELETE", "")}, "DELETE on public.issues at store/write.go:7:9, which cascades into public.claims"},
		{"cascading key update", false, withSources(cascadeSource{Schema: "public", Table: "issues", Cascades: true, Keys: []string{"key"}}),
			[]previousWrite{write("issues", "UPDATE", "key")}, "UPDATE of public.issues.key at store/write.go:7:9, which cascades into public.claims"},
		{"update of a column that cascades nothing", false, withSources(cascadeSource{Schema: "public", Table: "issues", Cascades: true, Keys: []string{"key"}}),
			[]previousWrite{write("issues", "UPDATE", "title")}, ""},
		{"delete from a table that cascades nothing", false, withSources(cascadeSource{Schema: "public", Table: "issues"}),
			[]previousWrite{write("issues", "DELETE", "")}, ""},
		{"truncate of any table the parent references", false, withSources(cascadeSource{Schema: "public", Table: "issues"}),
			[]previousWrite{write("issues", "TRUNCATE", "")}, "TRUNCATE on public.issues at store/write.go:7:9, which cascades into public.claims"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accepted, err := judgeForeignKey(fk, newTableFacts{Exists: tc.childExists}, tc.parent, tc.writes)
			if tc.want == "" {
				if err != nil || !strings.HasPrefix(accepted, replayAccepted) || !strings.Contains(accepted, "public.taskway_runs") || !strings.Contains(accepted, "public.claims") {
					t.Fatalf("judgement = %q, %v, want an acceptance naming both tables", accepted, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "public.taskway_runs adds a FOREIGN KEY referencing public.claims") || !strings.Contains(err.Error(), fk.SQL) {
				t.Fatalf("refusal = %v, want one naming %q, the foreign key and the statement", err, tc.want)
			}
		})
	}
}

func TestTheTaskwayMigrationPassesWhenThePreviousReleaseNeverDeletesAClaim(t *testing.T) {
	t.Parallel()
	result, err := classifyMigration(taskwayMigration(t), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.changes) != 0 || len(result.triggers) != 4 || len(result.foreignKeys) != 2 || len(result.indexes) != 1 {
		t.Fatalf("migration = %+v, want 4 trigger checks, 2 foreign key checks and 1 index check", result)
	}
	writes := []previousWrite{{Schema: "public", Table: "claims", Kind: "UPDATE", Column: "message_mark_at", At: "store/wake.go:84:21"}}
	claims := parentFacts{Exists: true, Schema: "public", Table: "claims", Columns: []string{"token"}}
	for _, trigger := range result.triggers {
		if _, err := judgeTrigger(trigger, newTableFacts{}); err != nil {
			t.Error(err)
		}
	}
	for _, fk := range result.foreignKeys {
		if _, err := judgeForeignKey(fk, newTableFacts{}, claims, writes); err != nil {
			t.Error(err)
		}
	}
}

// olderSource is the previous release's Go source with a package main that imports package store,
// whose function sends each statement to PostgreSQL on a pgx transaction: the first statement is
// at store/older.go:4:20, the next at line 5, and so on.
func olderSource(statements ...string) map[string]string {
	source := "package store\n" + sinkImports + "func older(ctx context.Context, tx pgx.Tx) { _ = tx.Query(ctx, `select 1`)\n"
	for _, statement := range statements {
		source += "\t_ = tx.Query(ctx, `" + statement + "`)\n"
	}
	return shippedSource(map[string]string{
		"cmd/older/main.go": "package main\n\nimport _ \"example.com/older/store\"\n\nfunc main() {}\n",
		"store/older.go":    source + "}\n",
	})
}

// sinkImports imports what a fixture's calls that send SQL need: context, and pgx, which the check
// does not resolve, as it resolves no package outside the previous release's source.
const sinkImports = "import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n"

// methodPackages is a source whose package jobs declares a method method of Image that runs its
// argument, and whose package caller calls a method of that name on an interface with psql and a
// DELETE, as pg/commit.go's hook.run(...) calls a field of the same name as capabilities' Image.run.
func methodPackages(method, caller string) map[string]string {
	files := map[string]string{
		"cmd/older/main.go": "package main\n\nimport (\n\t_ \"example.com/older/jobs\"\n\t_ \"example.com/older/other\"\n)\n\nfunc main() {}\n",
		"jobs/jobs.go": "package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink +
			"type Image struct{}\n" +
			"func (Image) " + method + "(name string, args ...string) error { return exec.Command(name, args...).Run() }\n" +
			"func Check() error { return Image{}." + method + "(\"git\", \"status\") }\n",
		"other/other.go": "package other\n",
	}
	call := "type runner interface{ " + method + "(name string, args ...string) error }\n" +
		"func Forget(r runner) error { return r." + method + "(\"psql\", \"-X\", \"-c\", \"delete from claims where token = 1\") }\n"
	files[caller+"/"+caller+".go"] += call
	return shippedSource(files)
}

// controlSink sends a statement that writes nothing, so a fixture has a call that sends SQL.
const controlSink = "func control(ctx context.Context, tx pgx.Tx) { _ = tx.Query(ctx, `select 1`) }\n"

// shippedSource is the previous release's source with files, in the module example.com/older.
func shippedSource(files map[string]string) map[string]string {
	sources := map[string]string{"go.mod": "module example.com/older\n\ngo 1.24\n"}
	maps.Copy(sources, files)
	return sources
}

// fileSHA256 is the hex SHA-256 of text, as a schema_version checksum column would keep it.
func fileSHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestPreviousUseReadsStatementsInsideExplainPrepareAndDo(t *testing.T) {
	t.Parallel()
	use, err := previousUse(olderSource(
		"explain (analyze, costs off) delete from claims where token = $1",
		"prepare rekey (text) as update claims set token = $1",
		"do $$ begin truncate public.inbox; end $$",
		"do $$ begin execute 'delete from outbox'; end $$",
		"select pg_catalog.to_regclass('public.probe')",
		"insert into public.probe values ($1)",
	))
	if err != nil {
		t.Fatal(err)
	}
	var writes []string
	for _, write := range use.Writes {
		writes = append(writes, write.description()+" at "+write.At)
	}
	want := []string{
		"DELETE on public.claims at store/older.go:4:20",
		"UPDATE of public.claims.token at store/older.go:5:20",
		"TRUNCATE on public.inbox at store/older.go:6:20",
		"dynamic SQL (EXECUTE) at store/older.go:7:20",
	}
	if !reflect.DeepEqual(writes, want) {
		t.Errorf("previous writes = %q, want %q", writes, want)
	}
	names := map[string]string{}
	for _, name := range use.Names {
		names[name.String()] = name.At
	}
	for name, at := range map[string]string{"claims": "store/older.go:4:20", "public.inbox": "store/older.go:6:20", "public.probe": "store/older.go:9:20"} {
		if names[name] != at {
			t.Errorf("the previous release names %s at %q, want %q (names %v)", name, names[name], at, names)
		}
	}
}

// TestGitFixturesIgnoreTheUsersHooks gives git a user configuration whose pre-commit hook fails: the
// fixture repository still commits.
func TestGitFixturesIgnoreTheUsersHooks(t *testing.T) {
	hooks := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\necho a user hook ran >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, []byte("[core]\n\thooksPath = "+hooks+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	gitRepository(t, map[string]string{"a.txt": "a\n"})
}

// TestWithoutTheReplayTheCheckRefusesEveryNewTableTriggerAndForeignKey runs check itself, the
// release job's command without -replay, on a repository whose candidate adds a migration.
func TestWithoutTheReplayTheCheckRefusesEveryNewTableTriggerAndForeignKey(t *testing.T) {
	sql := probeTrigger + "\n" + probeChild + "\n" +
		"create table public.probe_tree (id integer primary key, parent integer references public.probe_tree (id));\n"
	gitRepository(t, nil, map[string]string{daemon + "/internal/store/migrations/20990101000000_probe.up.sql": sql})
	refusals := check(io.Discard, "HEAD~1", "HEAD", false)
	for _, want := range []string{
		"trigger probe_block on public.probe: requires PostgreSQL replay",
		"public.probe_child adds a FOREIGN KEY referencing public.claims: requires PostgreSQL replay",
		"public.probe_tree adds a FOREIGN KEY referencing public.probe_tree: requires PostgreSQL replay",
	} {
		if refusals == nil || !strings.Contains(refusals.Error(), want) {
			t.Errorf("check without the replay = %v, want a refusal with %q", refusals, want)
		}
	}
}

// TestCheckHandsTheReplayThePreviousReleasesGoSQL runs check itself with -replay and reads the
// catalog it hands the replay: it holds the previous release's Go SQL writes.
func TestCheckHandsTheReplayThePreviousReleasesGoSQL(t *testing.T) {
	gitRepository(t, map[string]string{
		daemon + "/go.mod":            "module example.com/older\n\ngo 1.24\n",
		daemon + "/cmd/older/main.go": "package main\n\nimport _ \"example.com/older/store\"\n\nfunc main() {}\n",
		daemon + "/store/older.go":    "package store\n" + sinkImports + "const forget = `delete from claims where token = $1`\nfunc forgetClaim(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, forget) }\n",
	}, map[string]string{daemon + "/internal/store/migrations/20990101000000_probe.up.sql": probeChild + "\n"})
	handed := handedWrites(t)
	if want := "DELETE on public.claims at " + daemon + "/store/older.go:3:16"; !slices.Contains(handed, want) {
		t.Errorf("check handed the replay the writes %q, want one %q", handed, want)
	}
}

// TestCheckHandsTheReplayThePreviousReleasesEmbeddedSQL runs check itself with -replay on a
// repository whose previous release embeds a SQL file in a shipped package: the catalog it hands
// the replay holds that file's write. (The tester's round-4 probe.)
func TestCheckHandsTheReplayThePreviousReleasesEmbeddedSQL(t *testing.T) {
	gitRepository(t, map[string]string{
		daemon + "/go.mod":            "module example.com/older\n\ngo 1.24\n",
		daemon + "/cmd/older/main.go": "package main\n\nimport _ \"example.com/older/store\"\n\nfunc main() {}\n",
		daemon + "/store/older.go":    "package store\n\nimport (\"context\"; \"embed\"; pgx \"github.com/jackc/pgx/v5\")\n\n//go:embed writes.sql\nvar files embed.FS\n\n" + controlSink,
		daemon + "/store/writes.sql":  "delete from claims where token = 1;\n",
	}, map[string]string{daemon + "/internal/store/migrations/20990101000000_probe.up.sql": probeChild + "\n"})
	if handed := handedWrites(t); !slices.Contains(handed, "DELETE on public.claims at "+daemon+"/store/writes.sql") {
		t.Errorf("check handed the replay the writes %q, want the DELETE in store/writes.sql", handed)
	}
}

// TestCheckReadsAModuleALocalReplaceMapsOutsideTheDaemonSource runs check itself with -replay on a
// repository whose previous daemon reaches its own package through a module its go.mod maps to a
// directory beside packages/daemon, with a shorter path, as packages/envoy is: check reads that
// directory at the release too, and the daemon's module stays the main one.
func TestCheckReadsAModuleALocalReplaceMapsOutsideTheDaemonSource(t *testing.T) {
	gitRepository(t, map[string]string{
		daemon + "/go.mod":              "module example.com/older\n\ngo 1.24\n\nreplace example.com/kit => ../kit\n",
		daemon + "/cmd/older/main.go":   "package main\n\nimport _ \"example.com/kit\"\n\nfunc main() {}\n",
		daemon + "/store/older.go":      "package store\n" + sinkImports + "const forget = `delete from claims where token = $1`\nfunc forgetClaim(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, forget) }\n",
		"packages/kit/go.mod":           "module example.com/kit\n\ngo 1.24\n",
		"packages/kit/kit.go":           "package kit\n\nimport _ \"example.com/older/store\"\n",
		"packages/kit/cmd/kit/main.go":  "package main\n\nimport _ \"example.com/kit/unused\"\n\nfunc main() {}\n",
		"packages/kit/unused/unused.go": "package unused\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, `truncate claims`) }\n",
	}, map[string]string{daemon + "/internal/store/migrations/20990101000000_probe.up.sql": probeChild + "\n"})
	handed := handedWrites(t)
	if !slices.Contains(handed, "DELETE on public.claims at "+daemon+"/store/older.go:3:16") {
		t.Errorf("check handed the replay the writes %q, want the DELETE in store/older.go", handed)
	}
	if slices.ContainsFunc(handed, func(write string) bool { return strings.HasPrefix(write, "TRUNCATE") }) {
		t.Errorf("check handed the replay the writes %q, with the TRUNCATE only the other module's package main reaches", handed)
	}
}

// handedWrites runs check with -replay from HEAD~1 to HEAD and lists the writes it hands the replay.
func handedWrites(t *testing.T) []string {
	t.Helper()
	var handed []string
	replay := runReplay
	t.Cleanup(func() { runReplay = replay })
	runReplay = func(_ io.Writer, _, _, _ string, _ int, catalog replayCatalog) error {
		for _, write := range catalog.Writes {
			handed = append(handed, write.description()+" at "+write.At)
		}
		return nil
	}
	if err := check(io.Discard, "HEAD~1", "HEAD", true); err != nil {
		t.Fatal(err)
	}
	return handed
}

// TestSQLStatementsJudgesEachPieceWhereTheParserFails splits strings into the statements
// PostgreSQL would run. A piece whose parse fails at its first token is not SQL; one whose parse
// fails later is unparsed, which the check refuses. A psql meta-command line is not SQL, unless it
// runs other SQL.
func TestSQLStatementsJudgesEachPieceWhereTheParserFails(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"serving the clone as it was:":                                   nil,
		"fetch failed":                                                   {"FetchStmt"},
		"fetch failed; serving the clone as it was: ":                    {"FetchStmt"},
		"update failed: the claim moved":                                 {"unparsed"},
		"delete from claims where (":                                     {"unparsed"},
		"do the cleanup now":                                             {"unparsed"},
		"set local lock_timeout = '1s'; delete from claims":              {"VariableSetStmt", "DeleteStmt"},
		"begin; delete from claims where token = ?":                      {"TransactionStmt", "unparsed"},
		"select 1; delete from claims where (":                           {"SelectStmt", "unparsed"},
		"the claim ended; retry later":                                   nil,
		"/* a note */ serving the clone":                                 nil,
		"-- a note\nthe claim ended":                                     nil,
		"/* a /* nested */ note */ serving the clone":                    nil,
		"/* café */ serving the clone":                                   nil,
		"-- a note\nupdate the claim's row":                              {"unparsed"},
		"the claim ended; delete from claims where note = 'unterminated": {"unparsed"},
		"delete from claims where token = 1;\n":                          {"DeleteStmt"},
		"\\echo pruning claims\ndelete from claims where token = 1;\n":   {"DeleteStmt"},
		"  \\echo pruning claims\ndelete from claims where token = 1;\n": {"DeleteStmt"},
		"\\i prune_claims.sql\nselect 1;\n":                              {"unparsed", "SelectStmt"},
		"create rule keep as on insert to claims do also (delete from claims where token = 1; delete from claims where token = 2)":                            {"RuleStmt"},
		"\\echo adding the rule\ncreate rule keep as on insert to claims do also (delete from claims where token = 1; delete from claims where token = 2);\n": {"RuleStmt"},
	} {
		var got []string
		for _, statement := range sqlStatements(text) {
			if statement == nil {
				got = append(got, "unparsed")
				continue
			}
			got = append(got, strings.TrimPrefix(fmt.Sprintf("%T", statement.GetNode()), "*pg_query.Node_"))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("sqlStatements(%q) = %q, want %q", text, got, want)
		}
	}
}

// TestGoStatementsJudgesEveryPieceStrictly splits a string a Go call sends into the statements
// PostgreSQL would run: every piece that does not parse is unparsed, which the check refuses,
// prose and psql meta-commands included, since no psql reads it.
func TestGoStatementsJudgesEveryPieceStrictly(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"serving the clone as it was:":                                 {"unparsed"},
		"fetch failed":                                                 {"FetchStmt"},
		"fetch failed; serving the clone as it was: ":                  {"FetchStmt", "unparsed"},
		"\\echo pruning claims\ndelete from claims where token = 1;\n": {"unparsed"},
		"set local lock_timeout = '1s'; delete from claims":            {"VariableSetStmt", "DeleteStmt"},
		"-- a note\nthe claim ended":                                   {"unparsed"},
		"":                                                             nil,
	} {
		var got []string
		for _, statement := range goStatements(text) {
			if statement == nil {
				got = append(got, "unparsed")
				continue
			}
			got = append(got, strings.TrimPrefix(fmt.Sprintf("%T", statement.GetNode()), "*pg_query.Node_"))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("goStatements(%q) = %q, want %q", text, got, want)
		}
	}
}

// TestSanitizeIdentifierComputesPgxsSanitize compares the check's model of pgx's Identifier.Sanitize
// with the pgx this test links, on names with quotes, dots and NUL bytes, and requires that pgx's
// version to be one the model is of.
func TestSanitizeIdentifierComputesPgxsSanitize(t *testing.T) {
	t.Parallel()
	for _, parts := range [][]string{
		{"claims"}, {"public", "claims"}, {`we"ird`}, {`""`}, {"a.b"}, {"public.claims"}, {"clai\x00ms"}, {"\x00"},
		{`"`, ".", "\x00\x00"}, {""}, {"x\x00\"y", "z.w"}, {"café", "ünï"},
	} {
		if got, want := sanitizeIdentifier(parts), pgx.Identifier(parts).Sanitize(); got != want {
			t.Errorf("sanitizeIdentifier(%q) = %q, want pgx's %q", parts, got, want)
		}
	}
	version := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == pgxModule {
				version = dep.Version
				if dep.Replace != nil {
					version = dep.Replace.Version
				}
			}
		}
	}
	if version == "" {
		// A build without module information, such as Bazel's, links the version the daemon's
		// go.mod requires.
		gomod, err := os.ReadFile("../../go.mod")
		if err != nil {
			t.Fatalf("read the daemon's go.mod to find the linked pgx: %v", err)
		}
		version = goRequires(string(gomod))[pgxModule]
	}
	if !modeledPgx[version] {
		t.Fatalf("this test links pgx %q, which modeledPgx does not hold, so it does not test the model", version)
	}
	t.Logf("compared with pgx %s", version)
}

// TestEmbedPatternsReadsQuotedPathsAsGoDoes splits //go:embed directives as go/build does.
func TestEmbedPatternsReadsQuotedPathsAsGoDoes(t *testing.T) {
	t.Parallel()
	for directive, want := range map[string][]string{
		"*.up.sql":                     {"*.up.sql"},
		`"prune claims.sql" bare.sql`:  {"prune claims.sql", "bare.sql"},
		"`raw name.sql`\tall:fixtures": {"raw name.sql", "all:fixtures"},
		`"tab\tin.sql"`:                {"tab\tin.sql"},
		`"unterminated.sql`:            nil,
		`"joined.sql"next.sql`:         nil,
	} {
		if got := embedPatterns(directive); !reflect.DeepEqual(got, want) {
			t.Errorf("embedPatterns(%q) = %q, want %q", directive, got, want)
		}
	}
}

// TestTheReplayBuildsTheHarnessWhenThePreviousReleaseEmbedsSessionlogMigrations builds the harness
// database the replay hands the previous release's tests, and none for a release without
// sessionlog migrations.
func TestTheReplayBuildsTheHarnessWhenThePreviousReleaseEmbedsSessionlogMigrations(t *testing.T) {
	t.Setenv("LEGION_TEST_PG_DSN", testdb.ServerDSN(t))
	migration := embeddedMigration{migrationFile: migrationFile{Database: harnessDatabase, Version: 20990101000001},
		SQL: "create table schema_version (version bigint primary key);"}
	migration.Path = "a.up.sql"
	dsn, drop, err := replayHarness(io.Discard, replayCatalog{Migrations: []embeddedMigration{migration}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if dsn == "" {
		t.Fatal("the replay built no harness database for a previous release with a sessionlog migration")
	}
	ctx := pg.InClass(context.Background(), pg.ClassBoot)
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var versions []int64
	if err := pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select array_agg(version order by version) from schema_version`)).Scan(&versions)
	}); err != nil {
		t.Fatal(err)
	}
	if want := []int64{20990101000001}; !reflect.DeepEqual(versions, want) {
		t.Errorf("the harness database records %v, want %v", versions, want)
	}
	none, dropNone, err := replayHarness(io.Discard, replayCatalog{})
	if err != nil || none != "" {
		t.Errorf("replayHarness for a release without sessionlog migrations = %q, %v, want no database", none, err)
	}
	if dropNone != nil {
		dropNone()
	}
}

// TestTheReplayHandsThePreviousReleasesTestsTheHarnessDSN reads the environment the replay gives the
// previous release's tests, where the applier finds the harness database.
func TestTheReplayHandsThePreviousReleasesTestsTheHarnessDSN(t *testing.T) {
	t.Parallel()
	env := replayTestEnv("/bin/checker", "/tmp/migrations", "postgres://harness", 2)
	for _, want := range []string{replayHarnessDSN + "=postgres://harness", "LEGION_ROLLBACK_APPLIER=/bin/checker",
		"LEGION_ROLLBACK_MIGRATIONS=/tmp/migrations", "LEGION_ROLLBACK_EXPECTED=2"} {
		if !slices.Contains(env, want) {
			t.Errorf("the previous release's tests get %q, want %q in it", env, want)
		}
	}
}

// TestTheApplierOpensTheHarnessDatabaseTheReplayNames opens the database LEGION_ROLLBACK_HARNESS_DSN
// names, and none when it names none.
func TestTheApplierOpensTheHarnessDatabaseTheReplayNames(t *testing.T) {
	ctx := pg.InClass(context.Background(), pg.ClassBoot)
	t.Setenv(replayHarnessDSN, testdb.PlainDatabase(t, "rollback_harness"))
	harness, err := openReplayHarness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if harness == nil {
		t.Fatal("the applier opened no harness database, though LEGION_ROLLBACK_HARNESS_DSN names one")
	}
	defer harness.Close()
	if err := harness.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		var name string
		return tx.QueryRow(ctx, pg.Read("select pg_catalog.current_database()")).Scan(&name)
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(replayHarnessDSN, "")
	if none, err := openReplayHarness(ctx); err != nil || none != nil {
		t.Errorf("the applier with no harness DSN opened %v, %v, want none", none, err)
	}
}

// TestTheReplayBuildsTheHarnessDatabaseFromThePreviousSessionlogMigrations builds the harness
// database from two migrations given out of order: it applies both and records their versions.
func TestTheReplayBuildsTheHarnessDatabaseFromThePreviousSessionlogMigrations(t *testing.T) {
	t.Parallel()
	ctx := pg.InClass(context.Background(), pg.ClassBoot)
	later := embeddedMigration{migrationFile: migrationFile{Database: harnessDatabase, Version: 20990101000002}, SQL: "alter table log add column body text;"}
	later.Path = "b.up.sql"
	first := embeddedMigration{migrationFile: migrationFile{Database: harnessDatabase, Version: 20990101000001},
		SQL: "create table schema_version (version bigint primary key);\ncreate table log (id integer);"}
	first.Path = "a.up.sql"
	dsn, drop, err := buildHarnessDatabase(ctx, testdb.ServerDSN(t), []embeddedMigration{later, first})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var versions []int64
	var body bool
	if err := pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select array_agg(version order by version), exists (
			select from information_schema.columns where table_name = 'log' and column_name = 'body') from schema_version`)).Scan(&versions, &body)
	}); err != nil {
		t.Fatal(err)
	}
	if want := []int64{20990101000001, 20990101000002}; !reflect.DeepEqual(versions, want) || !body {
		t.Errorf("the harness database records %v (log.body %v), want %v with log.body", versions, body, want)
	}
}

func TestReplayRefusesATriggerOnANewTableThePreviousReleaseCanReach(t *testing.T) {
	t.Parallel()
	trigger := triggerCheck{Migration: "m.up.sql", SQL: "create trigger probe_block before insert on public.probe for each row execute function probe_block();",
		Name: "probe_block", Schema: "public", Table: "probe"}
	for _, tc := range []struct {
		name  string
		table newTableFacts
		want  string
	}{
		{"nothing reaches it", newTableFacts{}, ""},
		{"a relation of its name in another schema", newTableFacts{Shadows: []string{"review_archive.probe"}},
			"the previous catalog's review_archive.probe shares the name probe"},
		{"older SQL names it", newTableFacts{Named: []previousName{{Schema: "public", Table: "probe", At: "store/older.go:5:20"}}},
			"the previous release names public.probe at store/older.go:5:20"},
		{"older dynamic SQL", newTableFacts{Unknown: []previousWrite{{Unknown: "dynamic SQL (EXECUTE)", At: "function sweeper()"}}},
			"the previous release runs dynamic SQL (EXECUTE) at function sweeper(), which can write any table"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accepted, err := judgeTrigger(trigger, tc.table)
			if tc.want == "" {
				if err != nil || !strings.HasPrefix(accepted, replayAccepted) {
					t.Fatalf("judgement = %q, %v, want an acceptance", accepted, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), trigger.SQL) {
				t.Fatalf("refusal = %v, want one naming %q and the statement", err, tc.want)
			}
		})
	}
}

func TestReplayAcceptanceNamesOnlyTheTablesThatCascade(t *testing.T) {
	t.Parallel()
	fk := foreignKeyCheck{Migration: "m.up.sql", SQL: "create table taskway_runs (claim_token text primary key references claims (token) on delete cascade);",
		Table: "taskway_runs", ParentTable: "claims", ParentColumns: []string{"token"}}
	parent := parentFacts{Exists: true, Schema: "public", Table: "claims", Columns: []string{"token"}, Sources: []cascadeSource{
		{Schema: "public", Table: "issues", Cascades: true},
		{Schema: "public", Table: "owners"},
	}}
	accepted, err := judgeForeignKey(fk, newTableFacts{}, parent, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(accepted, "writes that cascade into it from public.issues;") || !strings.Contains(accepted, "no TRUNCATE on public.owners") {
		t.Errorf("acceptance = %q, want it to name public.issues as the one table that cascades and public.owners as checked for TRUNCATE alone", accepted)
	}
}

// The previous schemas and candidate migrations of the catalog tests.
const (
	claimsTable = "create table public.claims (token integer primary key, mark integer, over boolean);\n"
	probeBlock  = `create function public.probe_block() returns trigger language plpgsql as $$ begin raise exception 'an older write reached the new trigger'; end $$;
create trigger probe_block before insert on public.probe for each row execute function public.probe_block();`
	probeTrigger = "create table public.probe (id integer primary key);\n" + probeBlock
	probeChild   = "create table public.probe_child (token integer primary key references public.claims (token) on delete cascade);"
)

// claimsUpdated is the claims table with a BEFORE UPDATE row trigger that runs body.
func claimsUpdated(body string) string {
	return claimsTable + "create function public.claims_rekey() returns trigger language plpgsql as $$ " + body + " $$;\n" +
		"create trigger claims_rekey before update of mark on public.claims for each row execute function public.claims_rekey();\n"
}

// roomChain is a function that makes n lists with room, appends onto each list the elements of the
// next two, appends a DELETE on claims onto the last, and runs each element of the first. A scan
// that reads a list's room again for each path to it reads it about 2.7 times as often for each
// list more. After "package jobs\n" + sinkImports, its DELETE is at line n*3+1, and at column 18
// once n is 11 or more.
func roomChain(n int) string {
	var source strings.Builder
	source.WriteString("func forget(ctx context.Context, tx pgx.Tx) {\n")
	for i := range n {
		fmt.Fprintf(&source, "\tl%d := append(make([]string, 0, 4), \"delete from audit\")\n", i)
	}
	for i := 0; i+1 < n; i++ {
		fmt.Fprintf(&source, "\t_ = append(l%d, l%d...)\n", i, i+1)
		if i+2 < n {
			fmt.Fprintf(&source, "\t_ = append(l%d, l%d...)\n", i, i+2)
		}
	}
	fmt.Fprintf(&source, "\t_ = append(l%d, \"delete from claims\")\n", n-1)
	source.WriteString("\tfor _, sql := range l0 {\n\t\t_, _ = tx.Exec(ctx, sql)\n\t}\n}\n")
	return source.String()
}

// longList is a list literal of type typ with n elements, the i-th, from 1, item(i).
func longList(typ string, n int, item func(int) string) string {
	items := make([]string, n)
	for i := range n {
		items[i] = item(i + 1)
	}
	return typ + "{" + strings.Join(items, ", ") + "}"
}

// quotedName is the i-th of names of one length, none of which holds another.
func quotedName(i int) string { return fmt.Sprintf("%q", fmt.Sprintf("n%02d", i)) }

// The claims trigger and the issues trigger function of legion-v41.30.0, from
// 20261228174929_open_check_claims_over.up.sql, on the columns they read.
const previousClaims = `create table public.issues (key text primary key, status text not null default '');
create table public.claims (token text primary key, issue text, state text, role text, project text,
  over boolean not null default false, message_mark_at timestamptz);
create function claims_over_follows_state() returns trigger language plpgsql as $$
begin
  new.over := claims_over(new.state, new.issue, new.role);
  if new.over then
    if tg_op = 'INSERT' then
      new.message_mark_at := null;
    elsif not old.over then
      new.message_mark_at := null;
    end if;
  end if;
  return new;
end
$$;
create trigger claims_over_follows_state before insert or update of state, issue on claims
  for each row execute function claims_over_follows_state();
create function issues_status_moves_claims_over() returns trigger language plpgsql as $$
declare
  moved integer;
begin
  perform 1 from claims where issue = new.key for update;
  with marked as (
    update claims set over = claims_over_in(state, new.status, issue, role),
        message_mark_at = case when claims_over_in(state, new.status, issue, role) then null else message_mark_at end
      where issue = new.key and over is distinct from claims_over_in(state, new.status, issue, role)
      returning project)
  select count(*) into moved from marked where lower(project) = lower(split_part(new.key, '-', 1));
  if moved > 0 then
    insert into outbox (kind, issue, payload, attempts, next_at, last_error)
      values ('role_holders_publish', new.key, jsonb_build_object('issue', new.key), 0, now(), '')
      on conflict (issue) where kind = 'role_holders_publish'
      do update set next_at = least(outbox.next_at, excluded.next_at),
        lease_token = case when outbox.lease_token = '' or outbox.lease_token like '%+queued-again'
          then outbox.lease_token else outbox.lease_token || '+queued-again' end;
  end if;
  return null;
end
$$;
create trigger issues_status_moves_claims_over after insert on issues
  for each row execute function issues_status_moves_claims_over();
`

// replayVerdict builds the previous schema in a new store database and, unless harness is empty, a
// harness database with the schema harness, then judges the candidate migration and the previous
// release's Go source as the release does: the manifest the checker writes, read by
// replayCandidate against those databases, which then applies the candidate to the store
// database. A record, when not empty, is the reason of an accepted-migration record that takes each
// trigger and foreign key. It returns the Go scan's bound and the replay's output, and the refusal.
func replayVerdict(t *testing.T, previous, harness, candidate string, sources map[string]string, record string) (string, error) {
	t.Helper()
	ctx := pg.InClass(context.Background(), pg.ClassBoot)
	build := func(prefix, schema string) *pg.Pool {
		t.Helper()
		pool, err := pg.Open(ctx, testdb.PlainDatabase(t, prefix))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		if schema != "" {
			if err := pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
				_, err := tx.Exec(ctx, pg.Write(schema))
				return err
			}); err != nil {
				t.Fatalf("build the previous schema of %s: %v", prefix, err)
			}
		}
		return pool
	}
	databases := replayPools{store: build("rollback_catalog", previous)}
	if harness != "" {
		databases.harness = build("rollback_harness", harness)
	}
	part, err := classifyMigration(candidate, "")
	if err != nil {
		t.Fatal(err)
	}
	part.path = "candidate.up.sql"
	catalog := catalogOf([]migration{part})
	for i := range catalog.Triggers {
		catalog.Triggers[i].Record = record
	}
	for i := range catalog.ForeignKeys {
		catalog.ForeignKeys[i].Record = record
	}
	if err := catalog.readPrevious(sources); err != nil {
		return "", err
	}
	manifest, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, replayCatalogManifest), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	fmt.Fprintln(&out, catalog.Bounded) // the job prints the Go scan's bound before the replay
	err = replayCandidate(ctx, &out, databases, dir, func(ctx context.Context) error {
		return databases.store.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(candidate))
			return err
		})
	})
	return out.String(), err
}

func TestReplayJudgesNewTablesAgainstThePreviousCatalog(t *testing.T) {
	t.Parallel()
	const issuesAndClaims = `create table public.issues (key text primary key, title text, status text);
create table public.claims (token integer primary key, issue text references public.issues (key) on delete cascade on update cascade, over boolean);
`
	const ownersAndClaims = `create table public.owners (id integer primary key);
create table public.claims (token integer primary key, owner integer references public.owners (id));
`
	const partitionedClaims = `create table public.claims (token integer primary key) partition by range (token);
create table public.claims_low partition of public.claims for values from (0) to (100);
`
	const archivedClaims = "create schema review_archive;\ncreate table review_archive.claims (token integer primary key);\n"
	const archivedChild = "create table public.probe_child (token integer primary key references review_archive.claims (token));"
	const sweeper = "create function public.sweeper() returns void language plpgsql as $$ begin execute 'select 1'; end $$;\n"
	const selfReference = "create table public.probe (id integer primary key, parent integer references public.probe (id));"
	const selfCascadingClaims = `create table public.claims (token integer primary key, alternate integer unique, mark integer,
  constraint claims_link foreign key (token) references public.claims (alternate) on update cascade);
`
	const cyclingClaims = `create table public.claims (token integer primary key, alternate integer unique, mark integer);
create table public.intermediate (token integer primary key references public.claims (alternate) on update cascade);
alter table public.claims add constraint claims_cycle foreign key (token) references public.intermediate (token) on update cascade deferrable initially deferred;
`
	const treeFence = "create function public.legion_tree_fence() returns trigger language plpgsql as $$ begin return null; end $$;\n"
	runReplayRows(t, []replayRow{
		// The catalog reads themselves: the table a trigger is on, the new table, the parent's
		// primary key, and the foreign keys the walk follows up from the parent.
		{name: "a trigger on a table the previous release has", previous: claimsTable,
			candidate: "create function public.claims_block() returns trigger language plpgsql as $$ begin return null; end $$;\n" +
				"create trigger claims_block before truncate on public.claims for each statement execute function public.claims_block();",
			refusal: []string{"trigger claims_block on public.claims: the previous release has public.claims, and its writes there would fire the trigger"}},
		{name: "a trigger on a table the previous release has, which a record takes", previous: claimsTable,
			candidate: "create function public.claims_block() returns trigger language plpgsql as $$ begin return null; end $$;\n" +
				"create trigger claims_block before truncate on public.claims for each statement execute function public.claims_block();",
			record: "the probe's audit",
			accepted: []string{"rollback replay accepted by record: migration candidate.up.sql: trigger claims_block on public.claims: the previous release has public.claims, " +
				"and its writes there would fire the trigger: create trigger claims_block", "; accepted by record: the probe's audit"}},
		{name: "a trigger on a new table nothing reaches", previous: claimsTable, candidate: probeTrigger,
			accepted: []string{"trigger probe_block on public.probe (candidate.up.sql)"}},
		{name: "a child the previous release has", previous: claimsTable + "create table public.probe_child (token integer);", candidate: probeChild,
			refusal: []string{"referencing public.claims: the previous release has public.probe_child: create table"}},
		{name: "a delete of the parent", previous: claimsTable, candidate: probeChild, older: []string{"delete from claims where token = $1"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
		{name: "a delete of the parent, which a record takes", previous: claimsTable, candidate: probeChild, older: []string{"delete from claims where token = $1"},
			record: "the probe's audit",
			accepted: []string{"rollback replay accepted by record: migration candidate.up.sql: public.probe_child adds a FOREIGN KEY referencing public.claims: ",
				"DELETE on public.claims at store/older.go:4:20", "; accepted by record: the probe's audit"}},
		{name: "an update of another column of the parent", previous: claimsTable, candidate: probeChild,
			older:    []string{"update claims set mark = $1 where token = $2"},
			accepted: []string{"the foreign key from public.probe_child to public.claims (candidate.up.sql)"}},
		{name: "a reference that names no column reads the parent's primary key", previous: claimsTable,
			candidate: "create table public.probe_child (token integer references public.claims);", older: []string{"update claims set token = $1"},
			refusal: []string{"UPDATE of public.claims.token at store/older.go:4:20"}},
		{name: "a delete two cascading steps above the parent", previous: `create table public.root (id integer primary key);
create table public.middle (id integer primary key, root integer references public.root (id) on delete cascade);
create table public.claims (token integer primary key, middle integer references public.middle (id) on delete cascade);`,
			candidate: probeChild, older: []string{"delete from root where id = $1"},
			refusal: []string{"DELETE on public.root at store/older.go:4:20, which cascades into public.claims"}},
		{name: "a truncate of a table the parent references without a cascade", previous: ownersAndClaims, candidate: probeChild,
			older: []string{"truncate owners"}, refusal: []string{"TRUNCATE on public.owners at store/older.go:4:20"}},
		{name: "a delete of a table the parent references without a cascade", previous: ownersAndClaims, candidate: probeChild,
			older:    []string{"delete from owners where id = $1"},
			accepted: []string{"the foreign key from public.probe_child to public.claims", "no TRUNCATE on public.owners"}},
		{name: "an update of a key whose update cascades into the parent", previous: issuesAndClaims, candidate: probeChild,
			older: []string{"update issues set key = $1"}, refusal: []string{"UPDATE of public.issues.key at store/older.go:4:20, which cascades into public.claims"}},

		// A BEFORE UPDATE row trigger can change the key that an older UPDATE of another column
		// leaves alone.
		{name: "a BEFORE UPDATE trigger on the parent assigns the referenced key", previous: claimsUpdated("begin new.token := old.token + 100; return new; end"),
			candidate: probeChild, older: []string{"update claims set mark = $1 where token = $2"},
			refusal: []string{"BEFORE UPDATE trigger claims_rekey on public.claims runs claims_rekey(), which assigns NEW.token"}},
		{name: "a BEFORE UPDATE trigger on the parent assigns another column", previous: claimsUpdated("begin new.over := new.mark > 0; return new; end"),
			candidate: probeChild, older: []string{"update claims set mark = $1 where token = $2"},
			accepted: []string{"claims_rekey on public.claims"}},
		{name: "a BEFORE UPDATE trigger on the parent selects into NEW", previous: claimsUpdated("begin select old.* into new; return new; end"),
			candidate: probeChild, refusal: []string{"claims_rekey(), which assigns NEW whole"}},
		{name: "a BEFORE UPDATE trigger on the parent selects into the key", previous: claimsUpdated("begin select old.token + 1 into new.token; return new; end"),
			candidate: probeChild, refusal: []string{"claims_rekey(), which assigns NEW.token"}},
		{name: "a BEFORE UPDATE trigger on the parent returns another row", previous: claimsUpdated("declare r record; begin r := new; return r; end"),
			candidate: probeChild, refusal: []string{"claims_rekey(), which returns r, not NEW, OLD or NULL"}},
		// A BEFORE UPDATE trigger that returns OLD writes OLD, so OLD's key counts as much as NEW's.
		{name: "a BEFORE UPDATE trigger on the parent assigns OLD's key and returns OLD", previous: claimsUpdated("begin old.token := old.token + 100; return old; end"),
			candidate: probeChild, older: []string{"update claims set mark = $1 where token = $2"},
			refusal: []string{"BEFORE UPDATE trigger claims_rekey on public.claims runs claims_rekey(), which assigns OLD.token"}},
		{name: "a BEFORE UPDATE trigger on the parent selects into OLD", previous: claimsUpdated("begin select new.* into old; return old; end"),
			candidate: probeChild, refusal: []string{"claims_rekey(), which assigns OLD whole"}},
		// PostgreSQL resolves a CALL's INOUT targets only when it runs the CALL.
		{name: "a BEFORE UPDATE trigger on the parent passes the key to a procedure's INOUT argument",
			previous: "create procedure public.rekey(inout k integer) language plpgsql as $$ begin k := k + 100; end $$;\n" +
				claimsUpdated("begin call public.rekey(new.token); return new; end"),
			candidate: probeChild, older: []string{"update claims set mark = $1 where token = $2"},
			refusal: []string{"claims_rekey(), which runs a CALL, whose INOUT arguments the check cannot read"}},
		// PostgreSQL recomputes a stored generated key on each update of the columns it reads.
		{name: "a generated referenced key", previous: "create table public.claims (token integer generated always as (mark + 100) stored unique, mark integer);",
			candidate: probeChild, older: []string{"update claims set mark = $1"},
			refusal: []string{"public.claims.token is a generated column, which an older update of the columns it is computed from can change"}},
		{name: "a generated key whose update cascades into the parent", previous: `create table public.issues (title text, key text generated always as (title || '-k') stored unique);
create table public.claims (token integer primary key, issue text references public.issues (key) on delete cascade on update cascade);`,
			candidate: probeChild, older: []string{"update issues set title = $1"},
			refusal: []string{"public.issues.key is a generated column"}},
		{name: "a BEFORE UPDATE trigger on the parent in another language", previous: claimsTable +
			"create trigger claims_same before update on public.claims for each row execute function suppress_redundant_updates_trigger();",
			candidate: probeChild, refusal: []string{"BEFORE UPDATE trigger claims_same on public.claims runs suppress_redundant_updates_trigger(), an internal function"}},
		{name: "a BEFORE UPDATE trigger on a cascade source assigns its cascading key", previous: issuesAndClaims +
			"create function public.issues_rekey() returns trigger language plpgsql as $$ begin new.key := new.key || '-moved'; return new; end $$;\n" +
			"create trigger issues_rekey before update on public.issues for each row execute function public.issues_rekey();",
			candidate: probeChild, older: []string{"update issues set title = $1"},
			refusal: []string{"BEFORE UPDATE trigger issues_rekey on public.issues runs issues_rekey(), which assigns NEW.key"}},

		// The functions and rules of the previous catalog write as the older daemon does.
		{name: "a trigger function on another table deletes from the parent", previous: claimsTable +
			"create table public.issues (key text primary key, status text);\n" +
			"create function public.issues_forget_claims() returns trigger language plpgsql as $$ begin delete from public.claims where token = 1; return null; end $$;\n" +
			"create trigger issues_forget_claims after update on public.issues for each row execute function public.issues_forget_claims();",
			candidate: probeChild, older: []string{"update issues set status = $1"},
			refusal: []string{"DELETE on public.claims at function issues_forget_claims()"}},
		{name: "a trigger function on another table updates another column of the parent", previous: claimsTable +
			"create table public.issues (key text primary key, status text);\n" +
			"create function public.issues_mark_claims() returns trigger language plpgsql as $$ begin update public.claims set over = true where mark = 1; return null; end $$;\n" +
			"create trigger issues_mark_claims after update on public.issues for each row execute function public.issues_mark_claims();",
			candidate: probeChild, older: []string{"update issues set status = $1"},
			accepted: []string{"UPDATE of public.claims.over at function issues_mark_claims()"}},
		{name: "a rule on another table deletes from the parent", previous: claimsTable +
			"create table public.audit (id integer);\ncreate rule audit_forgets as on insert to public.audit do also delete from public.claims;",
			candidate: probeChild, older: []string{"insert into audit (id) values ($1)"},
			refusal: []string{"DELETE on public.claims at rule audit_forgets on public.audit"}},
		{name: "SQL functions delete from the parent", previous: claimsTable +
			"create function public.forget_claim(t integer) returns void begin atomic delete from public.claims where token = t; end;\n" +
			"create function public.forget_claims() returns void language sql as $$ delete from public.claims $$;",
			candidate: probeChild,
			refusal:   []string{"DELETE on public.claims at function forget_claim(integer)", "DELETE on public.claims at function forget_claims()"}},
		{name: "a function with dynamic SQL refuses a foreign key", previous: claimsTable + sweeper, candidate: probeChild,
			refusal: []string{"dynamic SQL (EXECUTE) at function sweeper(), which can write any table"}},
		{name: "a function with dynamic SQL refuses a trigger", previous: claimsTable + sweeper, candidate: probeTrigger,
			refusal: []string{"trigger probe_block on public.probe", "dynamic SQL (EXECUTE) at function sweeper(), which can write any table"}},

		// Views, rules and hierarchies reach the parent's rows under another name.
		{name: "a view over the parent", previous: claimsTable + "create view public.claim_marks as select token, mark from public.claims;",
			candidate: probeChild, refusal: []string{"the previous catalog has public.claim_marks, a view over public.claims"}},
		{name: "a rule on the parent", previous: claimsTable + "create rule claims_notify as on update to public.claims do also notify claims;",
			candidate: probeChild, refusal: []string{"the previous catalog has rule claims_notify on public.claims"}},
		{name: "a view over a cascade source", previous: issuesAndClaims + "create view public.open_issues as select key from public.issues;",
			candidate: probeChild, refusal: []string{"the previous catalog has public.open_issues, a view over public.issues"}},
		{name: "a partitioned parent", previous: partitionedClaims, candidate: probeChild,
			refusal: []string{"public.claims is partitioned", "public.claims_low is a partition of public.claims"}},
		{name: "a parent that is a partition", previous: partitionedClaims,
			candidate: "create table public.probe_child (token integer primary key references public.claims_low (token));",
			refusal:   []string{"public.claims_low is a partition of public.claims"}},
		{name: "a parent that inherits", previous: "create table public.claims_base (token integer);\n" +
			"create table public.claims (token integer primary key) inherits (public.claims_base);",
			candidate: probeChild, refusal: []string{"public.claims inherits from public.claims_base"}},
		{name: "a cascade source that inherits", previous: "create table public.issues_base (key text);\n" +
			"create table public.issues (key text primary key) inherits (public.issues_base);\n" +
			"create table public.claims (token integer primary key, issue text references public.issues (key) on delete cascade);",
			candidate: probeChild, refusal: []string{"public.issues inherits from public.issues_base"}},

		// Statements the Go source runs inside EXPLAIN, PREPARE and DO.
		{name: "an older EXPLAIN ANALYZE DELETE", previous: claimsTable, candidate: probeChild,
			older:   []string{"explain (analyze, costs off) delete from public.claims where token = $1"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
		{name: "an older prepared DELETE", previous: claimsTable, candidate: probeChild,
			older:   []string{"prepare forget (integer) as delete from claims where token = $1"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
		{name: "an older static DO block that deletes", previous: claimsTable, candidate: probeChild,
			older:   []string{"do $$ begin delete from public.claims where token = 2; end $$"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
		{name: "an older DO block with EXECUTE", previous: claimsTable, candidate: probeChild,
			older:   []string{"do $$ begin execute 'select 1'; end $$"},
			refusal: []string{"dynamic SQL (EXECUTE) at store/older.go:4:20, which can write any table"}},

		// The older release can name the new table, or another relation of its name.
		{name: "older Go SQL names the new table", previous: claimsTable, candidate: probeTrigger,
			older:   []string{"select pg_catalog.to_regclass('public.probe')", "insert into public.probe values ($1)"},
			refusal: []string{"trigger probe_block on public.probe", "the previous release names public.probe at store/older.go:5:20"}},
		{name: "an older function names the new table", previous: claimsTable +
			"create function public.fill_probe() returns void language plpgsql as $$ begin if pg_catalog.to_regclass('public.probe') is not null then insert into public.probe values (1); end if; end $$;",
			candidate: probeTrigger, refusal: []string{"the previous release names public.probe at function fill_probe()"}},
		{name: "a relation of the new table's name in another schema", previous: "create schema review_archive;\ncreate table review_archive.probe (id integer primary key);",
			candidate: probeTrigger, refusal: []string{"the previous catalog's table review_archive.probe shares the name probe"}},
		// The new table's name also takes over an unqualified older nextval('probe') or 'x'::probe.
		{name: "a sequence of the new table's name in another schema", previous: "create schema review_archive;\ncreate sequence review_archive.probe;",
			candidate: probeTrigger, refusal: []string{"the previous catalog's sequence review_archive.probe shares the name probe"}},
		{name: "a type of the new table's name in another schema", previous: "create schema review_archive;\ncreate domain review_archive.probe as integer;",
			candidate: probeTrigger, refusal: []string{"the previous catalog's type review_archive.probe shares the name probe"}},
		{name: "a self-referencing foreign key older SQL names", previous: claimsTable, candidate: selfReference,
			older:   []string{"insert into public.probe values ($1, $2)"},
			refusal: []string{"public.probe adds a FOREIGN KEY referencing public.probe", "the previous release names public.probe at store/older.go:4:20"}},
		{name: "a self-referencing foreign key nothing names", previous: claimsTable, candidate: selfReference,
			accepted: []string{"the foreign key from public.probe to public.probe (candidate.up.sql)"}},
		{name: "a new parent older SQL names", previous: claimsTable,
			candidate: "create table public.probe_parent (id integer primary key);\ncreate table public.probe_child (id integer references public.probe_parent (id));",
			older:     []string{"truncate public.probe_parent"},
			refusal:   []string{"referencing public.probe_parent", "the previous release names public.probe_parent at store/older.go:4:20"}},

		// An unqualified older write reaches its name in any schema; a qualified one only its own.
		{name: "an unqualified older delete reaches a parent outside public", previous: archivedClaims, candidate: archivedChild,
			older:   []string{"delete from claims where token = $1"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20, whose unqualified name can reach review_archive.claims"}},
		{name: "a qualified older delete of another schema's table", previous: archivedClaims + "create table public.claims (token integer primary key);",
			candidate: archivedChild, older: []string{"delete from public.claims where token = $1"},
			accepted: []string{"the foreign key from public.probe_child to review_archive.claims"}},

		// The tester's planted faults that no row caught at 48834f6e.
		{name: "an unqualified older name of the new table", previous: claimsTable, candidate: probeTrigger,
			older: []string{"insert into probe values ($1)"}, refusal: []string{"the previous release names probe at store/older.go:4:20"}},
		{name: "a truncate two non-cascading steps above the parent", previous: `create table public.root (id integer primary key);
create table public.middle (id integer primary key, root integer references public.root (id));
create table public.claims (token integer primary key, middle integer references public.middle (id));`,
			candidate: probeChild, older: []string{"truncate root cascade"},
			refusal: []string{"TRUNCATE on public.root at store/older.go:4:20, which cascades into public.claims"}},
		{name: "a previous function in another language", previous: claimsTable +
			"create function public.bump(integer) returns integer language internal strict as 'int4inc';",
			candidate: probeChild, refusal: []string{"a function in language internal at function bump(integer)"}},
		{name: "a BEFORE UPDATE trigger on the parent loops into NEW",
			previous:  claimsUpdated("begin for new in select * from public.claims limit 1 loop end loop; return new; end"),
			candidate: probeChild, refusal: []string{"claims_rekey(), which assigns NEW whole"}},
		{name: "a BEFORE UPDATE trigger on the parent declares its own new",
			previous:  claimsUpdated("begin declare new record; begin new := old; return new; end; end"),
			candidate: probeChild, refusal: []string{"claims_rekey(), which declares its own variable new"}},
		{name: "an older DO block in another language", previous: claimsTable, candidate: probeChild,
			older: []string{"do language plperl $$ 1; $$"}, refusal: []string{"a DO block in language plperl at store/older.go:4:20"}},
		{name: "a previous function loops over EXECUTE", previous: claimsTable +
			"create function public.scan() returns void language plpgsql as $$ declare r record; begin for r in execute 'select 1' loop end loop; end $$;",
			candidate: probeChild, refusal: []string{"dynamic SQL (EXECUTE) at function scan()"}},
		{name: "a previous function returns a query it executes", previous: claimsTable +
			"create function public.rows() returns setof integer language plpgsql as $$ begin return query execute 'select 1'; end $$;",
			candidate: probeChild, refusal: []string{"dynamic SQL (EXECUTE) at function rows()"}},
		{name: "a previous function opens a cursor for a query it executes", previous: claimsTable +
			"create function public.cur() returns void language plpgsql as $$ declare c refcursor; begin open c for execute 'select 1'; end $$;",
			candidate: probeChild, refusal: []string{"dynamic SQL (EXECUTE) at function cur()"}},

		// The check splits each string a Go call sends into the statements PostgreSQL would run and
		// reads each one.
		{name: "an older Go string that starts with a session command", previous: claimsTable, candidate: probeChild,
			older: []string{"set local lock_timeout = '1s'; delete from claims where token = 1"}, refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
		{name: "an older Go string with a statement the parser cannot read", previous: claimsTable, candidate: probeChild,
			older:   []string{"select 1; delete from claims where token = ?"},
			refusal: []string{"a statement the check cannot parse at store/older.go:4:20, which can write any table"}},
		// A Go call sends its string to PostgreSQL, which parses every piece: a piece the parser
		// cannot read refuses, whatever its first token. Prose that reaches no such call is not read.
		{name: "an older Go call that sends prose", previous: claimsTable, candidate: probeChild,
			older:   []string{"the claim ended; retry later", "update claims set mark = $1 where token = $2"},
			refusal: []string{"a statement the check cannot parse at store/older.go:4:20, which can write any table"}},
		{name: "an older Go call that sends a log message whose first clause parses as FETCH", previous: claimsTable, candidate: probeChild,
			older:   []string{"fetch failed; serving the clone as it was: "},
			refusal: []string{"a statement the check cannot parse at store/older.go:4:20, which can write any table"}},
		{name: "older prose that reaches no call that sends SQL", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{
				"cmd/older/main.go": "package main\n\nimport _ \"example.com/older/store\"\n\nfunc main() {}\n",
				"store/older.go": "package store\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
					"var errMoved = errors.New(\"update failed: the claim moved\")\n\nconst ended = `the claim ended; retry later`\n\n" + controlSink,
			}),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "an older string that starts like an UPDATE and does not parse", previous: claimsTable, candidate: probeChild,
			older:   []string{"update failed: the claim moved"},
			refusal: []string{"a statement the check cannot parse at store/older.go:4:20, which can write any table"}},
		{name: "an older DELETE cut off inside a parenthesis", previous: claimsTable, candidate: probeChild,
			older:   []string{"delete from claims where ("},
			refusal: []string{"a statement the check cannot parse at store/older.go:4:20, which can write any table"}},
		{name: "an older string that starts like a DO block and does not parse", previous: claimsTable, candidate: probeChild,
			older:   []string{"do the cleanup now"},
			refusal: []string{"a statement the check cannot parse at store/older.go:4:20, which can write any table"}},
		{name: "an older string whose DELETE after a statement is cut off inside a parenthesis", previous: claimsTable, candidate: probeChild,
			older:   []string{"select 1; delete from claims where ("},
			refusal: []string{"a statement the check cannot parse at store/older.go:4:20, which can write any table"}},

		// A function or procedure the older SQL defines runs its body when something calls it.
		{name: "an older string that defines a PL/pgSQL function and calls it", previous: claimsTable, candidate: probeChild,
			older:   []string{"create function public.erase_claim() returns void language plpgsql as $$ begin delete from public.claims where token = 1; end $$; select public.erase_claim()"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
		{name: "an older string that defines a SQL function", previous: claimsTable, candidate: probeChild,
			older:   []string{"create function public.erase_claim() returns void language sql as 'delete from public.claims where token = 1'"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
		{name: "an older string that defines a procedure", previous: claimsTable, candidate: probeChild,
			older:   []string{"create procedure public.erase_claims() language plpgsql as $$ begin truncate public.claims cascade; end $$"},
			refusal: []string{"TRUNCATE on public.claims at store/older.go:4:20"}},
		{name: "an older string that defines a function in another language", previous: claimsTable, candidate: probeChild,
			older:   []string{"create function public.erase_claim() returns void language plperl as $$ 1; $$"},
			refusal: []string{"a function in language plperl at store/older.go:4:20, which can write any table"}},

		// A foreign key of the parent to itself, or a cycle of foreign keys back to it, cascades an
		// update of another key into the referenced one.
		{name: "a parent whose own foreign key cascades a key update into it", previous: selfCascadingClaims, candidate: probeChild,
			older:   []string{"update claims set alternate = $1 where token = $2"},
			refusal: []string{"UPDATE of public.claims.alternate at store/older.go:4:20, which cascades into public.claims"}},
		{name: "a parent whose own foreign key cascades, updated in another column", previous: selfCascadingClaims, candidate: probeChild,
			older:    []string{"update claims set mark = $1 where token = $2"},
			accepted: []string{"the foreign key from public.probe_child to public.claims", "nor writes that cascade into it from public.claims"}},
		{name: "a cycle of two tables that cascades a key update into the parent", previous: cyclingClaims, candidate: probeChild,
			older:   []string{"update claims set alternate = $1 where token = $2"},
			refusal: []string{"UPDATE of public.claims.alternate at store/older.go:4:20, which cascades into public.claims"}},
		{name: "a BEFORE UPDATE trigger on a parent whose own foreign key cascades assigns that key", previous: selfCascadingClaims +
			"create function public.claims_move() returns trigger language plpgsql as $$ begin new.alternate := new.alternate + 1; return new; end $$;\n" +
			"create trigger claims_move before update of mark on public.claims for each row execute function public.claims_move();",
			candidate: probeChild, older: []string{"update claims set mark = $1 where token = $2"},
			refusal: []string{"BEFORE UPDATE trigger claims_move on public.claims runs claims_move(), which assigns NEW.alternate"}},

		// PostgreSQL names the new table's index, array type, sequences and constraint indexes after
		// it, and an unqualified older statement can reach an older object of one of those names.
		{name: "an older relation named like the new table's primary key",
			previous:  claimsTable + "create schema review_archive;\ncreate sequence review_archive.probe_pkey;",
			candidate: probeTrigger,
			refusal:   []string{"PostgreSQL creates index public.probe_pkey with public.probe, and the previous catalog's sequence review_archive.probe_pkey shares its name"}},
		{name: "an older type named like the new table's array type",
			previous:  "create schema review_archive;\ncreate domain review_archive._probe as text;",
			candidate: probeTrigger,
			refusal:   []string{"PostgreSQL creates type public._probe with public.probe, and the previous catalog's type review_archive._probe shares its name"}},
		{name: "an older relation named like the new table's identity sequence",
			previous:  "create schema review_archive;\ncreate table review_archive.probe_id_seq (id integer);",
			candidate: "create table public.probe (id integer generated always as identity primary key);\n" + probeBlock,
			refusal:   []string{"PostgreSQL creates sequence public.probe_id_seq with public.probe, and the previous catalog's table review_archive.probe_id_seq shares its name"}},
		{name: "an older relation named like the new table's unique constraint",
			previous:  "create schema review_archive;\ncreate view review_archive.probe_mark_key as select 1 as id;",
			candidate: "create table public.probe (id integer primary key, mark integer unique);\n" + probeBlock,
			refusal:   []string{"PostgreSQL creates index public.probe_mark_key with public.probe, and the previous catalog's view review_archive.probe_mark_key shares its name"}},
		{name: "an older relation named like a new child's primary key",
			previous:  claimsTable + "create schema review_archive;\ncreate table review_archive.probe_child_pkey (id integer);",
			candidate: probeChild,
			refusal:   []string{"PostgreSQL creates index public.probe_child_pkey with public.probe_child, and the previous catalog's table review_archive.probe_child_pkey shares its name"}},

		// The release's own case: legion-v41.30.0's claims with its BEFORE trigger, and the issues
		// trigger function that updates claims, against main's taskway migration.
		{name: "the taskway migration against the previous release's claims", previous: previousClaims + treeFence, candidate: taskwayMigration(t),
			older: []string{"update claims set message_mark_at = $2 where token = $1", "update claims set over = $1, state = $2 where token = $3"},
			accepted: []string{
				"trigger taskway_runs_tree_fence on public.taskway_runs", "trigger taskway_runs_truncate_fence on public.taskway_runs",
				"trigger taskway_turn_ends_tree_fence on public.taskway_turn_ends", "trigger taskway_turn_ends_truncate_fence on public.taskway_turn_ends",
				"the foreign key from public.taskway_runs to public.claims", "the foreign key from public.taskway_turn_ends to public.claims",
				"claims_over_follows_state on public.claims",
				"UPDATE of public.claims.over at function issues_status_moves_claims_over()",
				"UPDATE of public.claims.message_mark_at at function issues_status_moves_claims_over()",
				"the names PostgreSQL created with public.taskway_runs", "the names PostgreSQL created with public.taskway_turn_ends",
			}},
	})
}

// replayRow is a previous store schema, harness schema and Go source, a candidate migration, and
// what the replay says of them.
type replayRow struct {
	name      string
	previous  string
	harness   string // the harness database's schema; empty means the replay has no harness database
	candidate string
	older     []string          // the statements of olderSource, when sources is nil
	sources   map[string]string // the previous release's source
	refusal   []string          // each is in the refusal; none means the replay accepts
	accepted  []string          // each is in the replay's acceptance lines
	absent    []string          // each is in neither the refusal nor the output
	record    string            // the reason of a record that takes each trigger and foreign key
}

func runReplayRows(t *testing.T, rows []replayRow) {
	t.Helper()
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sources := tc.sources
			if sources == nil {
				sources = olderSource(tc.older...)
			}
			out, err := replayVerdict(t, tc.previous, tc.harness, tc.candidate, sources, tc.record)
			for _, unwanted := range tc.absent {
				if strings.Contains(out, unwanted) || err != nil && strings.Contains(err.Error(), unwanted) {
					t.Errorf("the verdict (%v, output %q) has %q", err, out, unwanted)
				}
			}
			if len(tc.refusal) == 0 {
				if err != nil {
					t.Fatalf("the replay refused: %v", err)
				}
				for _, want := range append([]string{replayAccepted}, tc.accepted...) {
					if !strings.Contains(out, want) {
						t.Errorf("acceptance lines = %q, want one with %q", out, want)
					}
				}
				return
			}
			for _, want := range tc.refusal {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %v, want one with %q (output %q)", err, want, out)
				}
			}
		})
	}
}

// TestReplayJudgesThePreviousReleasesShippedCode gives the previous release Go SQL and embedded
// files in packages its main packages reach or do not, and embedded migrations its databases
// record or do not.
func TestReplayJudgesThePreviousReleasesShippedCode(t *testing.T) {
	t.Parallel()
	const doExecute = "do $$ begin execute 'select 1'; end $$"
	const store = "package store\n" + sinkImports + controlSink
	const claimseed = "package claimseed\n" + sinkImports + "const seed = `" + doExecute + "`\nfunc seedClaims(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, seed) }\n"
	const seeded = "dynamic SQL (EXECUTE) at claimseed/claimseed.go:3:14, which can write any table"
	const shipped = "in the 2 Go files and 0 embedded files of the 2 packages that all 1 main packages of its module (cmd/older) import, since the source has no Dockerfile"
	mainOf := func(imports ...string) string {
		text := "package main\n\nimport (\n"
		for _, imported := range imports {
			text += "\t_ \"" + imported + "\"\n"
		}
		return text + ")\n\nfunc main() {}\n"
	}
	embedding := func(pattern string) string {
		return "package store\n\nimport (\"context\"; \"embed\"; pgx \"github.com/jackc/pgx/v5\")\n\n//go:embed " + pattern + "\nvar files embed.FS\n\n" + controlSink
	}
	const fence = doExecute + ";\n"
	const fencePath = "internal/store/migrations/20990101000000_fence.up.sql"
	storeMigration := shippedSource(map[string]string{
		"cmd/older/main.go":                  mainOf("example.com/older/internal/store/migrations"),
		"internal/store/migrations/embed.go": strings.Replace(embedding("*.up.sql"), "package store", "package migrations", 1),
		fencePath:                            fence,
	})
	const roles = "do $$ begin execute format('create role %I nologin', 'rollback_probe'); end $$;\n"
	const rolesPath = "internal/agentsession/sessionlog/migrations/20990101000001_roles.up.sql"
	sessionlogMigration := shippedSource(map[string]string{
		"cmd/older/main.go":                      mainOf("example.com/older/internal/agentsession/sessionlog"),
		"internal/agentsession/sessionlog/pg.go": strings.Replace(embedding("migrations/*.up.sql"), "package store", "package sessionlog", 1),
		rolesPath:                                roles,
	})
	const versions = "create table schema_version (version bigint primary key);\n"
	const storeRecords = versions + "insert into schema_version values (20990101000000);\n"
	const harnessRecords = versions + "insert into schema_version values (20990101000001);\n"
	const leftOut = "leaving out 1 embedded migrations its databases record as applied"
	// bridged is a previous release whose main package imports example.com/bridge, which its go.mod
	// replaces with dir, and whose package jobs deletes claims; extra adds files.
	const deleted = "DELETE on public.claims at jobs/jobs.go:3:16"
	const bridge = "package bridge\n\nimport _ \"example.com/older/jobs\"\n"
	bridged := func(replace string, extra map[string]string) map[string]string {
		files := map[string]string{
			"go.mod":            "module example.com/older\n\ngo 1.24\n\nreplace example.com/bridge => " + replace + "\n",
			"cmd/older/main.go": mainOf("example.com/bridge", "example.com/older/store"),
			"store/older.go":    store,
			"jobs/jobs.go":      "package jobs\n" + sinkImports + "const forget = `delete from claims where token = $1`\nfunc forgetClaim(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, forget) }\n",
		}
		maps.Copy(files, extra)
		return shippedSource(files)
	}
	dupMigrations := shippedSource(map[string]string{
		"cmd/older/main.go":                                        mainOf("example.com/older/internal/store/migrations"),
		"internal/store/migrations/embed.go":                       strings.Replace(embedding("*.up.sql"), "package store", "package migrations", 1),
		"internal/store/migrations/20990101000000_recorded.up.sql": "select 1;\n",
		"internal/store/migrations/20990101000000_other.up.sql":    "delete from claims where token = 1;\n",
	})
	const otherPath = "internal/store/migrations/20990101000000_other.up.sql"
	// goJobs is a previous release whose main package imports package jobs, with source.
	goJobs := func(source string) map[string]string {
		return shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/jobs"), "jobs/jobs.go": source})
	}
	// pgxJobs is goJobs with a go.mod that requires pgx at version.
	pgxJobs := func(version, source string) map[string]string {
		files := goJobs(source)
		files["go.mod"] = "module example.com/older\n\ngo 1.24\n\nrequire github.com/jackc/pgx/v5 " + version + "\n"
		return files
	}
	withFile := func(files map[string]string, name, text string) map[string]string {
		files[name] = text
		return files
	}
	// execJobs is goJobs with a control call and the os/exec run body in forget.
	execJobs := func(imports, body string) map[string]string {
		return goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\"" + imports + ")\n\n" + controlSink +
			"func forget() error {\n" + body + "\n}\n")
	}
	const sqlTextFunc = "func sqlText(s string) string { return \"'\" + strings.ReplaceAll(s, \"'\", \"''\") + \"'\" }\n"
	// orderSource is a package list, a struct field that holds it, a function that only reads a list
	// it is given, and a string a loop builds from the list in order, as record/step_starts.go's
	// phaseOrderSQL does with phase.Order.
	const orderSource = "var order = []string{\"planning\", \"testing\"}\ntype walk struct{ line []string }\nvar w = walk{line: order}\n" +
		"func place(list []string, at string) int {\n\tfor i, p := range list {\n\t\tif p == at {\n\t\t\treturn i\n\t\t}\n\t}\n\treturn -1\n}\n" +
		"func phases() string {\n\ttext := \"array[\"\n\tfor i, p := range order {\n\t\tif i > 0 {\n\t\t\ttext += \", \"\n\t\t}\n\t\ttext += \"'\" + p + \"'\"\n\t}\n\treturn text + \"]\"\n}\n"
	const sqlLiteralFunc = "func SQLLiteral(s string) string { return \"E'\" + strings.NewReplacer(`\\`, `\\\\`, `'`, `''`).Replace(s) + \"'\" }\n" +
		"func sqlText(s string) string { return SQLLiteral(s) }\n"
	// goMigrations is a previous release whose store migrations package embeds a migration with
	// text, and applies each one it embeds through a Go call when apply is set.
	goMigrations := func(text string, apply bool) map[string]string {
		imports := "\"context\"; \"embed\"; pgx \"github.com/jackc/pgx/v5\""
		body := ""
		if apply {
			imports += "; \"io/fs\""
			body = "func apply(ctx context.Context, tx pgx.Tx) error {\n\tnames, _ := fs.Glob(files, \"*.up.sql\")\n\tfor _, name := range names {\n" +
				"\t\ttext, _ := fs.ReadFile(files, name)\n\t\tif _, err := tx.Exec(ctx, string(text)); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\n"
		}
		return shippedSource(map[string]string{
			"cmd/older/main.go":                  mainOf("example.com/older/internal/store/migrations"),
			"internal/store/migrations/embed.go": "package migrations\n\nimport (" + imports + ")\n\n//go:embed *.up.sql\nvar files embed.FS\n\n" + controlSink + body,
			fencePath:                            text,
		})
	}
	// imaged is a previous release with two main packages, cmd/older, which reaches no write, and
	// cmd/fixture, which deletes claims, and the Dockerfile, when it is not empty.
	imaged := func(dockerfile string) map[string]string {
		files := map[string]string{
			"cmd/older/main.go":   mainOf("example.com/older/store"),
			"store/older.go":      store,
			"cmd/fixture/main.go": "package main\n" + sinkImports + "func main() {}\nfunc forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, `delete from claims where token = 1`) }\n",
		}
		if dockerfile != "" {
			files["docker/worker.Dockerfile"] = dockerfile
		}
		return shippedSource(files)
	}
	const dockerGo = "# syntax=docker/dockerfile:1\nFROM golang:1.27 AS go-base\nWORKDIR /src\n\nFROM go-base AS go\nCOPY . .\nCOPY go.mod ./\n"
	const fixtureDelete = "DELETE on public.claims at cmd/fixture/main.go:4:"
	const imageMain = "in the 2 Go files and 0 embedded files of the 2 packages that the 1 main packages its images build (cmd/older) import"
	// imagedTwice is imaged with the image that builds cmd/older and a second Dockerfile, tool.
	imagedTwice := func(tool string) map[string]string {
		sources := imaged(dockerGo + "RUN go build -o /out/older ./cmd/older\n")
		sources["docker/tool.Dockerfile"] = tool
		return sources
	}
	// besideImaged is imaged's module in packages/daemon, with the module beside it that its go.mod
	// maps, packages/envoy, and envoy's own module packages/envoy/infra, as in the repository: the
	// daemon's image builds cmd/older, and a second Dockerfile builds in packages/envoy/infra.
	besideImaged := func(dockerfile string) map[string]string {
		return map[string]string{
			"packages/daemon/go.mod":                   "module example.com/older\n\ngo 1.24\n\nreplace example.com/envoy => ../envoy\n",
			"packages/daemon/cmd/older/main.go":        mainOf("example.com/older/store"),
			"packages/daemon/store/older.go":           store,
			"packages/daemon/cmd/fixture/main.go":      "package main\n" + sinkImports + "func main() {}\nfunc forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, `delete from claims where token = 1`) }\n",
			"packages/daemon/docker/worker.Dockerfile": "FROM golang:1.27 AS go\nWORKDIR /src/packages/daemon\nCOPY packages/daemon /src/packages/daemon\nRUN go build -o /out/older ./cmd/older\n",
			"packages/envoy/go.mod":                    "module example.com/envoy\n\ngo 1.24\n",
			"packages/envoy/infra/go.mod":              "module example.com/infra\n\ngo 1.24\n\nreplace example.com/envoy => ../\n",
			"packages/envoy/infra/cmd/tool/main.go":    "package main\n\nfunc main() {}\n",
			"packages/envoy/deploy/tool.Dockerfile":    dockerfile,
		}
	}
	const besideStamp = "FROM golang:1.27 AS build\nWORKDIR /src/packages/envoy/infra\nCOPY packages/envoy /src/packages/envoy\n"
	const besideDelete = "DELETE on public.claims at packages/daemon/cmd/fixture/main.go:4:"
	const besideMain = "the 1 main packages its images build (packages/daemon/cmd/older)"
	runReplayRows(t, []replayRow{
		// The scan reads the non-test files of the packages the main packages import, whatever
		// their build constraints, and every package when an import of the module matches none.
		{name: "a package only a test file imports", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"), "store/older.go": store,
				"store/older_test.go": "package store\n\nimport _ \"example.com/older/claimseed\"\n", "claimseed/claimseed.go": claimseed}),
			accepted: []string{shipped}},
		{name: "a package a main package reaches through another", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/daemon"),
				"daemon/daemon.go":       "package daemon\n\nimport _ \"example.com/older/claimseed\"\n\nconst control = `select 1`\n",
				"claimseed/claimseed.go": claimseed}),
			refusal: []string{seeded}},
		{name: "a package reached through a file with build constraints", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"), "store/older.go": store,
				"store/hooks.go": "//go:build testhooks\n\npackage store\n\nimport _ \"example.com/older/claimseed\"\n", "claimseed/claimseed.go": claimseed}),
			refusal: []string{seeded}},
		{name: "an import of the module that matches no package", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/missing", "example.com/older/store"),
				"store/older.go": store, "claimseed/claimseed.go": claimseed}),
			refusal: []string{seeded}},
		{name: "an import of another module whose path starts like the module's", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store", "example.com/older2/claimseed"),
				"store/older.go": store, "claimseed/claimseed.go": claimseed}),
			accepted: []string{shipped}},
		{name: "main packages that reach no SQL", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": "package main\n\nfunc main() {}\n", "store/older.go": store}),
			refusal: []string{"found no call that sends SQL to PostgreSQL in the previous release's Go source"}},
		{name: "a source with no package main", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"store/older.go": store}),
			refusal: []string{"found no package main in the previous daemon's source"}},
		{name: "a source with no go.mod", previous: claimsTable, candidate: probeChild,
			sources: map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"), "store/older.go": store},
			refusal: []string{"found no go.mod that names a module in the previous daemon's source"}},

		// A module the go.mod maps to a local directory is part of the build: its packages can
		// import the module's own.
		{name: "a package a main package reaches through a module a local replace maps", previous: claimsTable, candidate: probeChild,
			sources: bridged("./bridge", map[string]string{"bridge/go.mod": "module example.com/bridge\n\ngo 1.24\n", "bridge/bridge.go": bridge}),
			refusal: []string{deleted}},
		{name: "a package a main package reaches through a module a local replace maps outside the source", previous: claimsTable, candidate: probeChild,
			sources: bridged("../bridge", map[string]string{"../bridge/go.mod": "module example.com/bridge\n\ngo 1.24\n", "../bridge/bridge.go": bridge}),
			refusal: []string{deleted}},
		{name: "a module a local replace maps to a directory the source does not hold", previous: claimsTable, candidate: probeChild,
			sources: bridged("../bridge", map[string]string{"claimseed/claimseed.go": claimseed}),
			refusal: []string{seeded}},
		{name: "a module a replace maps to another module", previous: claimsTable, candidate: probeChild,
			sources: bridged("example.com/fork v1.0.0", map[string]string{"bridge/go.mod": "module example.com/bridge\n\ngo 1.24\n", "bridge/bridge.go": bridge})},
		{name: "a package a main package reaches through a module a replace block maps", previous: claimsTable, candidate: probeChild,
			sources: bridged("./bridge", map[string]string{
				"go.mod":        "module example.com/older\n\ngo 1.24\n\nreplace (\n\texample.com/fork => example.com/fork v1.0.0\n\texample.com/bridge => ./bridge // local\n)\n",
				"bridge/go.mod": "module example.com/bridge\n\ngo 1.24\n", "bridge/bridge.go": bridge}),
			refusal: []string{deleted}},
		{name: "a module a local replace maps under the main module's path, to another directory", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{
				"go.mod":                 "module example.com/older\n\ngo 1.24\n\nreplace example.com/older/git => ./stockgit\n",
				"cmd/older/main.go":      mainOf("example.com/older/git", "example.com/older/store"),
				"store/older.go":         store,
				"stockgit/go.mod":        "module example.com/older/git\n\ngo 1.24\n",
				"stockgit/git.go":        "package git\n\nconst control = `select 1`\n",
				"claimseed/claimseed.go": claimseed,
			})},
		{name: "a module a local replace maps beside the daemon, with a shorter path", previous: claimsTable, candidate: probeChild,
			sources: map[string]string{
				"packages/daemon/go.mod":            "module example.com/older\n\ngo 1.24\n\nreplace example.com/kit => ../kit\n",
				"packages/daemon/cmd/older/main.go": mainOf("example.com/kit", "example.com/older/store"),
				"packages/daemon/store/older.go":    store,
				"packages/daemon/jobs/jobs.go":      "package jobs\n" + sinkImports + "const forget = `delete from claims where token = $1`\nfunc forgetClaim(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, forget) }\n",
				"packages/kit/go.mod":               "module example.com/kit\n\ngo 1.24\n",
				"packages/kit/kit.go":               "package kit\n\nimport _ \"example.com/older/jobs\"\n",
			},
			refusal: []string{"DELETE on public.claims at packages/daemon/jobs/jobs.go:3:16"}},

		// The scan reads a constant whole, also one built from another package's constants, and
		// refuses SQL joined with a name it cannot resolve.
		{name: "a constant a reached package joins from a fragment that is no statement alone", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/jobs"),
				"jobs/jobs.go": "package jobs\n" + sinkImports + "const cond = `token = 1`\n\nconst probe = `select 1 from claims where ` + cond + ` and token > 0`\n" +
					"func probeClaims(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, probe) }\n"}),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a constant a reached package builds from another package's constant", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/jobs"),
				"jobs/jobs.go": "package jobs\n\nimport (\"context\"; pgx \"github.com/jackc/pgx/v5\"; \"example.com/older/parts\")\n\nconst forget = parts.Prefix + \"public.claims where token = $1\"\n" +
					"func forgetClaim(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, forget) }\n",
				"parts/parts.go": "package parts\n\nconst Prefix = \"delete from \"\n"}),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:16"}},
		{name: "SQL a reached package joins with a constant of a package outside the source", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/jobs"),
				"jobs/jobs.go": "package jobs\n\nimport (\"context\"; pgx \"github.com/jackc/pgx/v5\"; \"example.com/other/parts\")\n\nconst forget = \"select 1; \" + parts.Rest\n" +
					"func forgetClaim(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, forget) }\n"}),
			refusal: []string{"a name the check cannot resolve at jobs/jobs.go:5:31, which can write any table"}},
		{name: "a log message a reached package joins with a call", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/jobs"),
				"jobs/jobs.go": "package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\nvar message = \"fetch failed; serving the clone as it was: \" + strings.TrimSpace(\"x\")\n\n" + controlSink}),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},

		// The tester's round-4 rows: an unresolvable import in a reached package that is not a main
		// package, and a reached package in a directory named for tests.
		{name: "an import of the module that matches no package, in a package main reaches", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{
				"cmd/older/main.go":      mainOf("example.com/older/store"),
				"store/older.go":         "package store\n\nimport _ \"example.com/older/missing\"\n\nconst control = `select 1`\n",
				"claimseed/claimseed.go": claimseed,
			}), refusal: []string{"dynamic SQL (EXECUTE) at claimseed/claimseed.go:3:14"}},
		{name: "a reached package in a directory named for tests", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{
				"cmd/older/main.go":            mainOf("example.com/older/store", "example.com/older/internal/testpg/seed"),
				"store/older.go":               store,
				"internal/testpg/seed/seed.go": "package seed\n" + sinkImports + "const seed = `" + doExecute + "`\nfunc seedClaims(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, seed) }\n",
			}), refusal: []string{"dynamic SQL (EXECUTE) at internal/testpg/seed/seed.go:3:14"}},

		// The scan reads the files those packages embed as SQL text.
		{name: "SQL a reached package embeds", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding("writes.sql"), "store/writes.sql": "delete from claims where token = 1;\n"}),
			refusal: []string{"DELETE on public.claims at store/writes.sql"}},
		{name: "a directory of fixtures a reached package embeds", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding("fixtures"), "store/fixtures/seed.sql": fence}),
			refusal: []string{"dynamic SQL (EXECUTE) at store/fixtures/seed.sql, which can write any table"}},
		{name: "an embedded file that is not SQL", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding("prompt.md"), "store/prompt.md": "Read the claim; then stop.\n"}),
			accepted: []string{"in the 2 Go files and 1 embedded files of the 2 packages"}},
		{name: "SQL a reached package embeds under a quoted name with a space", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding(`"prune claims.sql"`), "store/prune claims.sql": "delete from claims where token = 1;\n"}),
			refusal: []string{"DELETE on public.claims at store/prune claims.sql"}},
		{name: "SQL a reached package embeds under a backquoted name with a space", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding("`prune claims.sql`"), "store/prune claims.sql": "delete from claims where token = 1;\n"}),
			refusal: []string{"DELETE on public.claims at store/prune claims.sql"}},
		{name: "SQL a reached package embeds with a directive in a var block", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go":   "package store\n\nimport (\"context\"; \"embed\"; pgx \"github.com/jackc/pgx/v5\")\n\nvar (\n\t//go:embed writes.sql\n\tfiles embed.FS\n)\n\n" + controlSink,
				"store/writes.sql": "delete from claims where token = 1;\n"}),
			refusal: []string{"DELETE on public.claims at store/writes.sql"}},

		// A psql meta-command ends at the end of its line; the rest of the script is SQL.
		{name: "an embedded script whose psql meta-command line comes before a DELETE", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding("prune.sql"), "store/prune.sql": "\\echo pruning claims\ndelete from claims where token = 1;\n"}),
			refusal: []string{"DELETE on public.claims at store/prune.sql"}},
		{name: "the same embedded script without the meta-command line", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding("prune.sql"), "store/prune.sql": "delete from claims where token = 1;\n"}),
			refusal: []string{"DELETE on public.claims at store/prune.sql"}},
		{name: "an embedded script whose psql meta-command includes another file", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": embedding("prune.sql"), "store/prune.sql": "\\i prune_claims.sql\nselect 1;\n"}),
			refusal: []string{"a statement the check cannot parse at store/prune.sql, which can write any table"}},

		// An embedded migration is left out only when the database it migrates records its version,
		// with the same checksum or text where its schema_version keeps one.
		{name: "a store migration the store database records", previous: claimsTable + storeRecords, candidate: probeChild,
			sources: storeMigration, accepted: []string{leftOut}},
		{name: "a store migration the store database does not record", previous: claimsTable + versions, candidate: probeChild,
			sources: storeMigration, refusal: []string{"dynamic SQL (EXECUTE) at " + fencePath}},
		{name: "a store migration whose recorded checksum differs", candidate: probeChild, sources: storeMigration,
			previous: claimsTable + "create table schema_version (version bigint primary key, checksum text);\n" +
				"insert into schema_version values (20990101000000, '" + fileSHA256("select 1;\n") + "');",
			refusal: []string{"dynamic SQL (EXECUTE) at " + fencePath}},
		{name: "a store migration whose recorded checksum matches", candidate: probeChild, sources: storeMigration,
			previous: claimsTable + "create table schema_version (version bigint primary key, checksum text);\n" +
				"insert into schema_version values (20990101000000, '" + fileSHA256(fence) + "');",
			accepted: []string{leftOut}},
		{name: "a store migration whose recorded text differs", candidate: probeChild, sources: storeMigration,
			previous: claimsTable + "create table schema_version (version bigint primary key, sql text);\n" +
				"insert into schema_version values (20990101000000, 'select 1;');",
			refusal: []string{"dynamic SQL (EXECUTE) at " + fencePath}},
		{name: "a store migration whose recorded text matches", candidate: probeChild, sources: storeMigration,
			previous: claimsTable + "create table schema_version (version bigint primary key, sql text);\n" +
				"insert into schema_version values (20990101000000, $fence$" + fence + "$fence$);",
			accepted: []string{leftOut}},
		{name: "a store migration only the harness database records", previous: claimsTable + versions, harness: storeRecords,
			candidate: probeChild, sources: storeMigration, refusal: []string{"dynamic SQL (EXECUTE) at " + fencePath}},
		{name: "a sessionlog migration the harness database records", previous: claimsTable, harness: harnessRecords,
			candidate: probeChild, sources: sessionlogMigration, accepted: []string{leftOut}},
		{name: "a sessionlog migration the harness database does not record", previous: claimsTable, harness: versions,
			candidate: probeChild, sources: sessionlogMigration, refusal: []string{"dynamic SQL (EXECUTE) at " + rolesPath}},
		{name: "a sessionlog migration only the store database records", previous: claimsTable + harnessRecords, harness: versions,
			candidate: probeChild, sources: sessionlogMigration, refusal: []string{"dynamic SQL (EXECUTE) at " + rolesPath}},
		{name: "a sessionlog migration without a harness database", previous: claimsTable,
			candidate: probeChild, sources: sessionlogMigration, refusal: []string{"dynamic SQL (EXECUTE) at " + rolesPath}},

		// The exemption is of a file: a version two files share leaves out only the one whose
		// recorded checksum matches, and neither without a checksum.
		{name: "a store migration that shares its recorded version with a file whose checksum matches", candidate: probeChild, sources: dupMigrations,
			previous: claimsTable + "create table schema_version (version bigint primary key, checksum text);\n" +
				"insert into schema_version values (20990101000000, '" + fileSHA256("select 1;\n") + "');",
			refusal: []string{"DELETE on public.claims at " + otherPath}},
		{name: "two store migrations that share a recorded version without a checksum", candidate: probeChild, sources: dupMigrations,
			previous: claimsTable + storeRecords, refusal: []string{"DELETE on public.claims at " + otherPath}},
		{name: "a store migration whose version the store does not record, though it records a later one", candidate: probeChild, sources: storeMigration,
			previous: claimsTable + versions + "insert into schema_version values (20990101000001);\n",
			refusal:  []string{"dynamic SQL (EXECUTE) at " + fencePath}},
		{name: "an embedded file named like a migration outside the migration directories", candidate: probeChild,
			previous: claimsTable + storeRecords,
			sources: shippedSource(map[string]string{
				"cmd/older/main.go":                         mainOf("example.com/older/store"),
				"store/older.go":                            embedding("fixtures"),
				"store/fixtures/20990101000000_seed.up.sql": doExecute + ";\n",
			}), refusal: []string{"dynamic SQL (EXECUTE) at store/fixtures/20990101000000_seed.up.sql"}},

		// Only a table named schema_version records versions, as the previous release's sessionlog
		// requires; a view of the name records none.
		{name: "a store migration a view named schema_version lists", candidate: probeChild, sources: storeMigration,
			previous: claimsTable + "create view schema_version as select 20990101000000::bigint as version;\n",
			refusal:  []string{"dynamic SQL (EXECUTE) at " + fencePath}},
		{name: "a sessionlog migration a harness view named schema_version lists", previous: claimsTable, candidate: probeChild,
			sources: sessionlogMigration, harness: "create view schema_version as select 20990101000001::bigint as version;\n",
			refusal: []string{"dynamic SQL (EXECUTE) at " + rolesPath}},
		{name: "a store migration a partitioned schema_version records", candidate: probeChild, sources: storeMigration,
			previous: claimsTable + "create table schema_version (version bigint primary key) partition by range (version);\n" +
				"create table schema_version_all partition of schema_version default;\n" +
				"insert into schema_version values (20990101000000);\n",
			accepted: []string{leftOut}},

		// Calls that send SQL, found by type, and the values that reach them.
		{name: "a call on a value whose type is outside the source, through an embedded field", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; \"github.com/jackc/pgx/v5/pgxpool\")\n" +
				"type store struct{ *pgxpool.Pool }\n" +
				"func (s store) forget(ctx context.Context) { _, _ = s.Exec(ctx, `delete from claims where token = 1`) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:65"}},
		{name: "a wrapper function the check derives from the call it makes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func run(ctx context.Context, tx pgx.Tx, sql string) { _, _ = tx.Exec(ctx, sql) }\n" +
				"func outer(ctx context.Context, tx pgx.Tx, sql string) { run(ctx, tx, sql) }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { outer(ctx, tx, `delete from claims where token = 1`) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:62"}},
		{name: "a wrapper method the check derives from the call it makes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"type wrapped struct{ tx pgx.Tx }\n" +
				"func (w wrapped) Exec(ctx context.Context, sql string) { _, _ = w.tx.Exec(ctx, sql) }\n" +
				"func forget(ctx context.Context, w wrapped) { w.Exec(ctx, `delete from claims where token = 1`) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:59"}},
		{name: "SQL a field holds, which a function literal's result gives", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"type statement struct{ sql string }\n" +
				"func build(text func() string) statement { sql := text(); return statement{sql: sql} }\n" +
				"func write(sql string) statement { return build(func() string { return sql }) }\n" +
				"func (s statement) run(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, s.sql) }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { write(`delete from claims where token = 1`).run(ctx, tx) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:7:53"}},
		{name: "a Sprintf template with constant arguments", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; \"fmt\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"const table = \"claims\"\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, fmt.Sprintf(\"delete from %s where token = %d\", table, 1)) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:67"}},
		{name: "a Sprintf template with a runtime argument", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; \"fmt\"; \"os\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, fmt.Sprintf(\"delete from %s where token = 1\", os.Getenv(\"ROLLBACK_TABLE\"))) }\n"),
			refusal: []string{"the result of os.Getenv at jobs/jobs.go:3:113, which can write any table"}},
		{name: "a runtime table name, which can be the parent", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; \"os\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"delete from \"+os.Getenv(\"ROLLBACK_TABLE\")) }\n"),
			refusal: []string{"the result of os.Getenv at jobs/jobs.go:3:82, which can write any table"}},
		{name: "a runtime table name, which can name the new table", previous: claimsTable, candidate: probeTrigger,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; \"os\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"insert into \"+os.Getenv(\"ROLLBACK_TABLE\")+\" values (1)\") }\n"),
			refusal: []string{"trigger probe_block on public.probe", "the result of os.Getenv at jobs/jobs.go:3:82, which can write any table"}},
		{name: "table names a range reads from a list", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n" +
				"\tfor _, table := range []string{\"audit\", \"claims\"} {\n" +
				"\t\t_, _ = tx.Exec(ctx, \"delete from \"+table+\" where token = 1\")\n" +
				"\t}\n" +
				"}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:23"}},
		{name: "a variable each branch assigns", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func forget(ctx context.Context, tx pgx.Tx, all bool) {\n" +
				"\tsql := `select 1`\n" +
				"\tif all {\n" +
				"\t\tsql = `delete from claims`\n" +
				"\t}\n" +
				"\t_, _ = tx.Exec(ctx, sql)\n" +
				"}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:6:9"}},
		{name: "a database/sql handle of a driver that is not PostgreSQL's, by a constant name", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; \"database/sql\")\n" +
				"func forget(ctx context.Context, dsn string) {\n" +
				"\tdb, _ := sql.Open(\"clickhouse\", dsn)\n" +
				"\t_, _ = db.Exec(`delete from claims where token = 1`)\n" +
				"\ttx, _ := db.BeginTx(ctx, nil)\n" +
				"\t_, _ = tx.ExecContext(ctx, `delete from claims where token = 2`)\n" +
				"}\n" +
				"func control(ctx context.Context, db *sql.DB) { _, _ = db.ExecContext(ctx, `select 1`) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a database/sql handle of a driver named at runtime", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"database/sql\"; \"os\")\n" +
				"func forget(dsn string) {\n" +
				"\tdb, _ := sql.Open(os.Getenv(\"ROLLBACK_DRIVER\"), dsn)\n" +
				"\t_, _ = db.Exec(`delete from claims where token = 1`)\n" +
				"}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:17"}},
		{name: "a database/sql handle of PostgreSQL's driver", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import \"database/sql\"\n" +
				"func forget(dsn string) {\n" +
				"\tdb, _ := sql.Open(\"pgx\", dsn)\n" +
				"\t_, _ = db.Exec(`delete from claims where token = 1`)\n" +
				"}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:17"}},
		{name: "psql running a command", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import \"os/exec\"\n" +
				"func forget(dsn string) error { return exec.Command(\"psql\", dsn, \"-c\", `delete from claims where token = 1`).Run() }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:3:72"}},
		{name: "psql reading its standard input", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import \"os/exec\"\n" +
				"func forget(dsn string) error { return exec.Command(\"psql\", dsn).Run() }\n"),
			refusal: []string{"SQL psql reads from its standard input at jobs/jobs.go:3:40, which can write any table"}},
		{name: "psql running a script file", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import \"os/exec\"\n" +
				"func forget(dsn string) error { return exec.Command(\"psql\", dsn, \"-f\", \"prune.sql\").Run() }\n"),
			refusal: []string{"a script file psql runs at jobs/jobs.go:3:40, which can write any table"}},
		{name: "psql and another program, each from the list a range reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import \"os/exec\"\n" +
				"const program = \"legion-testpg\"\n" +
				"func check(dsn string) error {\n" +
				"\trun := func(name string, argv ...string) error { return exec.Command(name, argv...).Run() }\n" +
				"\tsteps := [][]string{{program, \"check\"}, {\"psql\", \"-X\", dsn, \"-c\", \"create database probe\"}, {\"psql\", \"-X\", dsn, \"-c\", \"drop database probe\"}}\n" +
				"\tfor _, step := range steps {\n" +
				"\t\tif err := run(step[0], step[1:]...); err != nil {\n" +
				"\t\t\t_ = run(program, \"stop\")\n" +
				"\t\t\treturn err\n" +
				"\t\t}\n" +
				"\t}\n" +
				"\treturn run(program, \"stop\")\n" +
				"}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		// A path a join ends with a part that names no last element of its own takes the last
		// element of the parts before it, or one the check cannot resolve.
		{name: "a program a path join ends with an empty part, under a directory the check cannot resolve", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"path/filepath\"; \"strings\"", "\treturn exec.Command(filepath.Join(strings.Repeat(\"a\", 2), \"\"), \"status\").Run()"),
			refusal: []string{"an os/exec program the check cannot resolve (the result of strings.Repeat), which can be an SQL client"}},
		{name: "a program a path join ends with a part that leaves the directory", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"path/filepath\"; \"strings\"", "\treturn exec.Command(filepath.Join(strings.Repeat(\"a\", 2), \"bin/..\", \"..\"), \"status\").Run()"),
			refusal: []string{"an os/exec program the check cannot resolve (a path whose last element the check cannot resolve), which can be an SQL client"}},
		{name: "a program a path join ends with its name, under a directory the check cannot resolve", previous: claimsTable, candidate: probeChild,
			sources:  execJobs("; \"path/filepath\"; \"strings\"", "\treturn exec.Command(filepath.Join(strings.Repeat(\"a\", 2), \"bin\", \"x/../git\"), \"status\").Run()"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a program a path join ends with psql's name, under a directory the check cannot resolve", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"path/filepath\"; \"strings\"", "\treturn exec.Command(filepath.Join(strings.Repeat(\"a\", 2), \"psql\"), \"-c\", \"delete from claims where token = 1\").Run()"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:7:"}},
		{name: "a program a path join gives, whose last element a joined path names under a directory the check cannot resolve", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"path/filepath\"; \"strings\"", "\tbin := filepath.Join(strings.Repeat(\"a\", 2), \"psql\")\n\treturn exec.Command(filepath.Join(strings.Repeat(\"b\", 2), bin), \"-c\", \"delete from claims where token = 1\").Run()"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:8:"}},
		{name: "a program a path join ends with an empty part, under a directory an outside input gives", previous: claimsTable, candidate: probeChild,
			sources:  execJobs("; \"os\"; \"path/filepath\"", "\treturn exec.Command(filepath.Join(os.Getenv(\"TOOLS\"), \"\"), \"status\").Run()"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a program from the result of os.Getenv at jobs/jobs.go:7:"}},
		{name: "a program os/exec runs that the check cannot name", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"os/exec\"; \"strings\")\n" +
				"func forget(name string) error { return exec.Command(strings.Repeat(name, 1), \"prune\").Run() }\n"),
			refusal: []string{"an os/exec program the check cannot resolve (the result of strings.Repeat), which can be an SQL client at jobs/jobs.go:3:"}},

		// A part of a command an outside input gives is outside the check and listed; every part
		// the release builds is read, whatever program runs it, and a value that crosses a message
		// from the release stays the release's.
		{name: "a program an outside input names, whose arguments the release builds and name no SQL", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"os\"; \"os/exec\")\n" +
				"func forget() error { return exec.Command(os.Getenv(\"ROLLBACK_TOOL\"), \"prune\").Run() }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a program from the result of os.Getenv at jobs/jobs.go:3:30"}},
		{name: "a program an outside input names, with an UPDATE the release builds after -c", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"os\"", "\treturn exec.Command(os.Getenv(\"PSQL\"), \"-c\", \"update claims set token = 2 where token = 1\").Run()"),
			refusal: []string{"UPDATE of public.claims.token at jobs/jobs.go:7:"}},
		{name: "a wrapper that runs a program an outside input names, with SQL the release builds", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"os\"", "\treturn exec.Command(\"sudo\", os.Getenv(\"TOOL\"), \"-c\", \"delete from claims\").Run()"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:7:"}},
		{name: "a standard input the release gives a program an outside input names", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"os\"; \"strings\"", "\tcmd := exec.Command(os.Getenv(\"TOOL\"))\n\tcmd.Stdin = strings.NewReader(\"delete from claims\")\n\treturn cmd.Run()"),
			refusal: []string{"a standard input jobs/jobs.go:8:2 gives a program an outside input names"}},
		{name: "a wrapper argument an outside input gives", previous: claimsTable, candidate: probeChild,
			sources:  execJobs("; \"os\"", "\treturn exec.Command(\"kubectl\", \"exec\", os.Getenv(\"POD\"), \"--\", \"true\").Run()"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of kubectl from the result of os.Getenv at jobs/jobs.go:7:"}},
		{name: "a command a message the release encodes carries to the program that runs it", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"encoding/json\"; \"os/exec\")\n" +
				"type request struct{ Argv []string }\n" +
				"func send() []byte { body, _ := json.Marshal(request{Argv: []string{\"psql\", \"-c\", \"delete from claims\"}}); return body }\n" +
				"func serve(body []byte) error {\n\tvar r request\n\t_ = json.Unmarshal(body, &r)\n\treturn exec.Command(r.Argv[0], r.Argv[1:]...).Run()\n}\n"),
			refusal: []string{"an os/exec program the check cannot resolve (a list or map that code at jobs/jobs.go:4:60 can change after its literal), which can be an SQL client at jobs/jobs.go:8:9"}},
		{name: "a wrapper used as a value", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func run(ctx context.Context, tx pgx.Tx, sql string) { _, _ = tx.Exec(ctx, sql) }\n" +
				"var runner = run\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { runner(ctx, tx, `delete from claims`) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:"}},
		{name: "a method of an interface of the source with a string parameter", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"type execer interface{ Exec(ctx context.Context, sql string, args ...any) error }\n" +
				"func forget(ctx context.Context, e execer) { _ = e.Exec(ctx, `delete from claims where token = 1`) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:62"}},
		{name: "SQL an interface method's result gives", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"type namer interface{ Table() string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, n namer) { _, _ = tx.Exec(ctx, \"delete from \"+n.Table()) }\n"),
			refusal: []string{"the result of the interface method Table at jobs/jobs.go:4:91, which can write any table"}},
		{name: "a string appended in place", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n" +
				"\tsql := `delete from claims`\n" +
				"\tsql += ` where token = 1`\n" +
				"\t_, _ = tx.Exec(ctx, sql)\n" +
				"}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a field a call outside the source can set", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"type config struct{ Query string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, data []byte) {\n" +
				"\tvar c config\n" +
				"\t_ = json.Unmarshal(data, &c)\n" +
				"\t_, _ = tx.Exec(ctx, c.Query)\n" +
				"}\n"),
			refusal: []string{"a field of config, which a message a decoding call reads sets at jobs/jobs.go:6:27, which can write any table"}},
		{name: "a parameter of a method no call reaches", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"type job struct{}\n" +
				"func (job) Run(ctx context.Context, tx pgx.Tx, sql string) { _, _ = tx.Exec(ctx, sql) }\n"),
			refusal: []string{"a parameter of the method Run, which no call in the source reaches at jobs/jobs.go:4:48, which can write any table"}},
		{name: "a COPY into the new table", previous: claimsTable, candidate: probeTrigger,
			sources: goJobs("package jobs\n" +
				"import (\"context\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func fill(ctx context.Context, tx pgx.Tx, rows pgx.CopyFromSource) { _, _ = tx.CopyFrom(ctx, pgx.Identifier{\"public\", \"probe\"}, []string{\"id\"}, rows) }\n"),
			refusal: []string{"trigger probe_block on public.probe", "the previous release names public.probe at jobs/jobs.go:3:94"}},
		{name: "a statement a batch queues", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import pgx \"github.com/jackc/pgx/v5\"\n" +
				"func forget(b *pgx.Batch) { b.Queue(`delete from claims where token = 1`) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:3:37"}},
		{name: "SQL in a constant that reaches no call", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"\n" +
				"const forget = `delete from claims where token = 1`\n"),
			refusal: []string{"found no call that sends SQL to PostgreSQL in the previous release's Go source"}},

		// The image set: only the main packages the release's Dockerfiles build count, and every
		// one when the check cannot read which those are.
		{name: "a main package no image builds, which writes the parent", previous: claimsTable, candidate: probeChild,
			sources:  imaged(dockerGo + "RUN CGO_ENABLED=0 go build -tags \"$TAGS\" -ldflags \"-X main.revision=${REV}\" \\\n\t-o /out/older ./cmd/older\n"),
			accepted: []string{imageMain}},
		{name: "a source without a Dockerfile, whose every main package counts", previous: claimsTable, candidate: probeChild,
			sources: imaged(""), refusal: []string{fixtureDelete}},
		{name: "an image build of packages the check cannot name", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build ./cmd/... && go build -o /out/older ./cmd/older\n"), refusal: []string{fixtureDelete}},
		{name: "an image build of a package that is no main package", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && go build ./store\n"), refusal: []string{fixtureDelete}},
		{name: "an image build after a subshell's cd", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN (cd cmd && true) && go build -o /out/older ./cmd/older\n"), accepted: []string{imageMain}},
		{name: "an image build after a here-document", previous: claimsTable, candidate: probeChild,
			sources:  imaged(dockerGo + "RUN python3 - <<'PY'\nfrom os import path\nPY\nRUN go build -o /out/older ./cmd/older\n"),
			accepted: []string{imageMain}},
		{name: "an image build in a stage no COPY fills", previous: claimsTable, candidate: probeChild,
			sources: imaged("FROM golang:1.27 AS source\nWORKDIR /src\nCOPY . .\nFROM golang:1.27 AS go\nWORKDIR /src\nRUN go build -o /out/older ./cmd/older\n"),
			refusal: []string{fixtureDelete}},
		{name: "an image build in a stage whose base stage a COPY fills", previous: claimsTable, candidate: probeChild,
			sources:  imaged("FROM golang:1.27 AS source\nWORKDIR /src\nCOPY . .\nFROM source AS go\nRUN go build -o /out/older ./cmd/older\n"),
			accepted: []string{imageMain}},
		{name: "an image build of a package by its import path", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go install example.com/older/cmd/older golang.org/x/tools/gopls@v0.20.0\n"), accepted: []string{imageMain}},
		// Words the shell expands: an import path that a parameter ends, which cannot name the
		// module's, counts as another module's, as worker.Dockerfile's gopls@v${GOPLS_VERSION} does;
		// one that can name the module's, a backquoted command, and a parameter outside quotes,
		// which can split into flags that move the packages, cannot be named.
		{name: "an image build of another module's package at a version a parameter gives", previous: claimsTable, candidate: probeChild,
			sources:  imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && go install \"golang.org/x/tools/gopls@v${GOPLS_VERSION}\"\n"),
			accepted: []string{imageMain}},
		{name: "an image build of a package a parameter ends that can be the module's", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && go build -o /out/ \"example.com/old${SUFFIX}\"\n"), refusal: []string{fixtureDelete}},
		{name: "an image build of packages a backquoted command names", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && go build -o /out/ `cat targets`\n"), refusal: []string{fixtureDelete}},
		{name: "an image build with a flag value a parameter outside quotes gives", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -tags $TAGS -o /out/older ./cmd/older\n"), refusal: []string{fixtureDelete}},
		{name: "an image build with a flag value a parameter inside quotes gives", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -tags \"$TAGS\" -o /out/older ./cmd/older\n"), accepted: []string{imageMain}},
		// Paths go build reads as directories: an absolute one, and a Go file's.
		{name: "an image build of a package by its absolute path", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && go build -o /out/fixture /src/cmd/fixture\n"), refusal: []string{fixtureDelete}},
		{name: "an image build of a package by its Go file", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && cd cmd/fixture && go build -o /out/fixture main.go\n"), refusal: []string{fixtureDelete}},
		// A go build the shell does not run as a command of the line: in a word sh -c runs, or in
		// the JSON form, which runs its words with no shell.
		{name: "an image build inside a word sh runs", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && sh -c 'go build -o /out/fixture ./cmd/fixture'\n"), refusal: []string{fixtureDelete}},
		{name: "an image build of the JSON form", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older\nRUN [\"go\", \"build\", \"-o\", \"/out/fixture\", \"./cmd/fixture\"]\n"), refusal: []string{fixtureDelete}},
		// Go files a glob names, and a flag a parameter outside quotes ends, which can split into
		// packages.
		{name: "an image build of Go files a glob names", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && go build -o /out/fixture cmd/fixture/*.go\n"), refusal: []string{fixtureDelete}},
		{name: "an image build with a flag a parameter outside quotes ends", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -ldflags=$LDFLAGS -o /out/older ./cmd/older\n"), refusal: []string{fixtureDelete}},
		// A stage of a module at the root of the source holds its source when a COPY puts any part
		// of it there, by a directory or by a glob.
		{name: "an image build of a package a parameter names, in a stage a COPY of one directory of the module fills", previous: claimsTable, candidate: probeChild,
			sources: imagedTwice("FROM golang:1.27 AS build\nWORKDIR /src\nCOPY store /src/store\nRUN go build -o /out/ $PKG\n"), refusal: []string{fixtureDelete}},
		{name: "an image build of a package a parameter names, in a stage a COPY of a glob fills", previous: claimsTable, candidate: probeChild,
			sources: imagedTwice("FROM golang:1.27 AS build\nWORKDIR /src\nCOPY st* /src/\nRUN go build -o /out/ $PKG\n"), refusal: []string{fixtureDelete}},
		{name: "an image build of a package a parameter names, in a stage no COPY fills", previous: claimsTable, candidate: probeChild,
			sources: imagedTwice("FROM golang:1.27 AS build\nWORKDIR /src\nRUN go build -o /out/ $PKG\n"), accepted: []string{imageMain}},

		// A go build in a stage that holds none of the main module's source compiles none of its
		// packages from the source, whatever its words name, as buckets.Dockerfile's build of
		// envoy-infra with $(nats-server-stamp.sh) and frontdoor-tailscale.Dockerfile's build of
		// the tailscale source go mod download fetched do. Each way the stage can hold the module's
		// source keeps every main package of the module: a COPY of its directory beside a go.work,
		// a COPY of the whole context or of a directory that holds the module's, a bind mount, a
		// COPY from another stage, a base stage's COPY, an ADD of a URL, and a COPY of a path a
		// parameter or a glob gives. A go install can fetch a package of the module at a version.
		{name: "an image build in another module's stage, of a word the check cannot name", previous: claimsTable, candidate: probeChild,
			sources:  besideImaged(besideStamp + "RUN CGO_ENABLED=0 go build -trimpath $(../scripts/stamp.sh) -o /out/tool ./cmd/tool\n"),
			accepted: []string{besideMain}},
		{name: "an image build in another module's stage, of a directory no COPY fills", previous: claimsTable, candidate: probeChild,
			sources:  besideImaged(besideStamp + "RUN go -C /src/fetched build -o /out/fetched ./cmd/fetched\n"),
			accepted: []string{besideMain}},
		{name: "an image build of a directory no COPY fills, in a stage that holds the module", previous: claimsTable, candidate: probeChild,
			sources: imaged(dockerGo + "RUN go build -o /out/older ./cmd/older && go -C /fetched build -o /out/fetched ./cmd/fetched\n"), refusal: []string{fixtureDelete}},
		{name: "an image build in another module's directory, in a stage that holds the module and a go.work", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS build\nWORKDIR /src/packages/envoy/infra\nCOPY go.work /src/go.work\nCOPY packages/daemon /src/packages/daemon\n" +
				"COPY packages/envoy /src/packages/envoy\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's directory with -modfile, in a stage a COPY of the whole context fills", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS build\nCOPY . /src\nWORKDIR /src/packages/envoy/infra\nRUN go build -modfile=/src/packages/daemon/go.mod $PACKAGE\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's directory, in a stage a COPY of the directory that holds both fills", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS build\nCOPY packages /src/packages\nWORKDIR /src/packages/envoy/infra\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image install in another module's stage, of a word the check cannot name", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "RUN go install \"$TOOL\"\n"), refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a bind mount of the module", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "RUN --mount=type=bind,source=packages/daemon,target=/src/packages/daemon go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a bind mount of another stage", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS source\nCOPY packages/daemon /src/packages/daemon\n" + besideStamp +
				"RUN --mount=type=bind,from=source,source=/src,target=/src/older go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a cache mount", previous: claimsTable, candidate: probeChild,
			sources:  besideImaged(besideStamp + "RUN --mount=type=cache,target=/go/pkg/mod go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			accepted: []string{besideMain}},
		{name: "an image build in another module's stage, with a COPY from another stage", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS source\nCOPY packages/daemon /src/packages/daemon\n" + besideStamp +
				"COPY --from=source /src/packages/daemon /src/packages/daemon\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, whose base stage a COPY of the module fills", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS source\nCOPY packages/daemon /src/packages/daemon\nFROM source AS build\nWORKDIR /src/packages/envoy/infra\n" +
				"COPY packages/envoy /src/packages/envoy\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with an ADD of a URL", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "ADD https://example.com/older.tar.gz /src/older\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a COPY of a path a parameter gives", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "COPY $SOURCE /src/older\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a COPY of a glob that can name the module", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "COPY packages/dae* /src/older/\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a cache mount of another stage", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS source\nCOPY packages/daemon /src/packages/daemon\n" + besideStamp +
				"RUN --mount=type=cache,from=source,source=/src,target=/src/older go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a mount of the whole context", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "RUN --mount=target=/src/context go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, whose base stage a COPY from another stage fills", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS source\nCOPY packages/daemon /src/packages/daemon\nFROM golang:1.27 AS base\nCOPY --from=source /src /src\n" +
				"FROM base AS build\nWORKDIR /src/packages/envoy/infra\nCOPY packages/envoy /src/packages/envoy\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, whose base stage a COPY of a glob fills", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS base\nCOPY packages/dae* /src/older/\n" +
				"FROM base AS build\nWORKDIR /src/packages/envoy/infra\nCOPY packages/envoy /src/packages/envoy\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a COPY of the JSON form", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "COPY [\"packages/daemon\", \"/src/packages/daemon\"]\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with an ADD of a file, which can be an archive it unpacks", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "ADD packages/envoy/infra/go.mod /src/older/\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with an ADD of a directory of another module", previous: claimsTable, candidate: probeChild,
			sources:  besideImaged(besideStamp + "ADD packages/envoy/infra /src/infra\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			accepted: []string{besideMain}},
		// Files from another stage hold the module's source only where that stage can; those of an
		// image, or of a stage a parameter names, can. As envoy's Dockerfile does, a build inside a
		// word bash runs, in a stage with a COPY from a stage that holds none of the module, counts
		// none of its main packages.
		{name: "an image build inside a word bash runs, in another module's stage with a COPY from a stage that holds none of the module", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS web\nWORKDIR /repo\nCOPY packages/envoy/infra packages/envoy/infra\n" + besideStamp +
				"COPY --from=web /repo/packages/envoy/infra/go.mod ./go.mod\nRUN bash -c 'mapfile -t flags < <(../scripts/stamp.sh) && go build \"${flags[@]}\" -o /out/tool ./cmd/tool'\n"),
			accepted: []string{besideMain}},
		{name: "an image build in another module's stage, with a bind mount of a stage that holds none of the module", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS tools\nCOPY packages/envoy/infra /tools\n" + besideStamp +
				"RUN --mount=type=bind,from=tools,source=/tools,target=/tools go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			accepted: []string{besideMain}},
		{name: "an image build in another module's stage, with a COPY from an image", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "COPY --from=ghcr.io/example/older:1 /src /src/older\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, with a bind mount of an image", previous: claimsTable, candidate: probeChild,
			sources: besideImaged(besideStamp + "RUN --mount=type=bind,from=ghcr.io/example/older:1,source=/src,target=/src/older go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, whose base is a stage named in another case", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("FROM golang:1.27 AS Source\nCOPY packages/daemon /src/packages/daemon\nFROM SOURCE AS build\nWORKDIR /src/packages/envoy/infra\n" +
				"COPY packages/envoy /src/packages/envoy\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},
		{name: "an image build in another module's stage, whose base a parameter names", previous: claimsTable, candidate: probeChild,
			sources: besideImaged("ARG BASE=source\nFROM golang:1.27 AS source\nCOPY packages/daemon /src/packages/daemon\nFROM ${BASE} AS build\nWORKDIR /src/packages/envoy/infra\n" +
				"COPY packages/envoy /src/packages/envoy\nRUN go build $(../scripts/stamp.sh) ./cmd/tool\n"),
			refusal: []string{besideDelete}},

		// An embedded file a Go call sends is read strictly, as the migration it is: the exemption of
		// a migration its database records applies.
		{name: "an embedded migration a Go call sends, which the store records", candidate: probeChild, previous: claimsTable + storeRecords,
			sources: goMigrations("\\echo applying\ndelete from claims where token = 1;\n", true), accepted: []string{leftOut}},
		{name: "an embedded migration a Go call sends, which the store does not record", candidate: probeChild, previous: claimsTable + versions,
			sources: goMigrations("\\echo applying\nselect 1;\n", true), refusal: []string{"a statement the check cannot parse at " + fencePath}},
		{name: "an embedded migration no Go call sends", candidate: probeChild, previous: claimsTable + versions,
			sources: goMigrations("\\echo applying\nselect 1;\n", false), accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "an embedded file an embed.FS method reads", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": "package store\n\nimport (\"context\"; \"embed\"; pgx \"github.com/jackc/pgx/v5\")\n\n//go:embed writes.sql\nvar files embed.FS\n\n" +
					"func write(ctx context.Context, tx pgx.Tx) { text, _ := files.ReadFile(\"writes.sql\"); _, _ = tx.Exec(ctx, string(text)) }\n",
				"store/writes.sql": "\\echo writing\nselect 1;\n"}),
			refusal: []string{"a statement the check cannot parse at store/writes.sql"}},
		{name: "a ReadFile of a name the embedded files do not hold", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": "package store\n\nimport (\"context\"; \"embed\"; \"io/fs\"; pgx \"github.com/jackc/pgx/v5\")\n\n//go:embed writes.sql\nvar files embed.FS\n\n" +
					"func write(ctx context.Context, tx pgx.Tx) { text, _ := fs.ReadFile(files, \"missing.sql\"); _, _ = tx.Exec(ctx, string(text)) }\n",
				"store/writes.sql": "select 1;\n"}),
			refusal: []string{`a ReadFile of "missing.sql", which the embedded files do not hold at store/older.go:8:`}},

		// pgx's Identifier.Sanitize, as the pinned pgx computes it: it drops NUL bytes.
		{name: "a table a pgx.Identifier sanitizes, as the pinned pgx does", previous: claimsTable, candidate: probeChild,
			sources: pgxJobs("v5.13.0", "package jobs\n"+sinkImports+
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"delete from \"+pgx.Identifier{\"public\", \"clai\\x00ms\"}.Sanitize()+\" where token = 1\") }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:3:"}},
		{name: "a table a pgx.Identifier sanitizes from a parameter, with pgx imported under its own name", previous: claimsTable, candidate: probeChild,
			sources: pgxJobs("v5.13.0", "package jobs\nimport (\"context\"; \"github.com/jackc/pgx/v5\")\n"+
				"func clear(ctx context.Context, tx pgx.Tx, table string) { _, _ = tx.Exec(ctx, \"delete from \"+(pgx.Identifier{table}).Sanitize()) }\n"+
				"func forget(ctx context.Context, tx pgx.Tx) { clear(ctx, tx, \"claims\") }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:3:"}},
		{name: "a table a pgx.Identifier sanitizes, under a pgx the check does not model", previous: claimsTable, candidate: probeChild,
			sources: pgxJobs("v5.5.0", "package jobs\n"+sinkImports+
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"delete from \"+pgx.Identifier{\"public\", \"claims\"}.Sanitize()) }\n"),
			refusal: []string{`a pgx.Identifier Sanitize of pgx "v5.5.0", whose Sanitize the check does not model`}},

		// An integer strconv formats is one numeric token, read as 0 and as -1.
		{name: "a token strconv formats", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strconv\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func forget(ctx context.Context, tx pgx.Tx, token int64) { _, _ = tx.Exec(ctx, \"delete from claims where token = \"+strconv.FormatInt(token, 10)) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:"}},
		{name: "an integer strconv formats where a negative one does not parse", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strconv\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func label(ctx context.Context, tx pgx.Tx, n int) { _, _ = tx.Query(ctx, \"select 1 as c\"+strconv.Itoa(n)) }\n"),
			refusal: []string{"a statement the check cannot parse at jobs/jobs.go:5:"}},

		// A join of a list the check reads in order, and the string-literal placeholder of a
		// function of the exact quoting shape.
		{name: "a join of a list literal", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, strings.Join([]string{\"delete from claims\", \"where token = 1\"}, \" \")) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:"}},
		{name: "a join of a list append builds", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"select 1\"}\n\tparts = append(parts, \"from audit\")\n\t_, _ = tx.Exec(ctx, strings.Join(parts, \" \"))\n}\n"),
			refusal: []string{"a join of a list the check cannot read in order at jobs/jobs.go:8:"}},
		{name: "a string the quoting function quotes, as a string literal", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + sqlTextFunc +
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from claims where note = \"+sqlText(note)) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:6:"}},
		{name: "a string the quoting function quotes, where a table name goes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + sqlTextFunc +
				"func forget(ctx context.Context, tx pgx.Tx, table string) { _, _ = tx.Exec(ctx, \"delete from \"+sqlText(table)) }\n"),
			refusal: []string{"a statement the check cannot parse at jobs/jobs.go:6:"}},
		{name: "a string the quoting function quotes, in a source that names standard_conforming_strings", previous: claimsTable, candidate: probeChild,
			sources: withFile(goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n"+sqlTextFunc+
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from audit where note = \"+sqlText(note)) }\n"),
				"db/conn.go", "package db\n\nconst options = \"standard_conforming_strings=off\"\n"),
			refusal: []string{"a string sqlText quotes, which the check does not read, since db/conn.go:3 sets standard_conforming_strings=off in a connection string or option at jobs/jobs.go:6:"}},
		{name: "a string the quoting function quotes, in a source that pairs standard_conforming_strings with off", previous: claimsTable, candidate: probeChild,
			sources: withFile(goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n"+sqlTextFunc+
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from audit where note = \"+sqlText(note)) }\n"),
				"db/left.go", "package db\n\nvar left = map[string]string{\n\t\"standard_conforming_strings\": \"off\",\n}\n"),
			refusal: []string{"since db/left.go:4 pairs standard_conforming_strings with the value off"}},
		{name: "a string the quoting function quotes, in a source that names standard_conforming_strings without off", previous: claimsTable, candidate: probeChild,
			sources: withFile(withFile(goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n"+sqlTextFunc+
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from claims where note = \"+sqlText(note)) }\n"),
				"db/settings.txt", "standard_conforming_strings\n"), "db/notes.sql", "-- an escape string literal reads the same whatever standard_conforming_strings the session sets\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:6:"}},
		// An escape string literal a function of SQLLiteral's shape writes reads the same whatever
		// standard_conforming_strings is: a value it writes resolves, and refuses only where no
		// literal can stand.
		{name: "an escape string literal SQLLiteral writes, in a source that pairs standard_conforming_strings with off", previous: claimsTable, candidate: probeChild,
			sources: withFile(goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n"+sqlLiteralFunc+
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from audit where note = \"+sqlText(note)) }\n"),
				"db/left.go", "package db\n\nvar left = map[string]string{\n\t\"standard_conforming_strings\": \"off\",\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "an escape string literal SQLLiteral writes where a table name stands", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + sqlLiteralFunc +
				"func forget(ctx context.Context, tx pgx.Tx, table string) { _, _ = tx.Exec(ctx, \"delete from \"+sqlText(table)) }\n"),
			refusal: []string{"a statement the check cannot parse at jobs/jobs.go:7:"}},
		{name: "an escape string literal whose backslashes stay single", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func sqlText(s string) string { return \"E'\" + strings.NewReplacer(`'`, `''`).Replace(s) + \"'\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from audit where note = \"+sqlText(note)) }\n"),
			refusal: []string{"the result of Replace on a value whose type the check cannot resolve"}},
		{name: "a string a function of another quoting shape quotes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func sqlText(s string) string { return \"'\" + strings.ReplaceAll(s, \"'\", \"\\\\'\") + \"'\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"delete from audit where note = \"+sqlText(os.Getenv(\"NOTE\"))) }\n"),
			refusal: []string{"the result of os.Getenv at jobs/jobs.go:6:"}},

		// A string a loop builds from its own value, unrolled in order over a list literal or a
		// package list the source only ranges over or indexes.
		{name: "a string a loop builds over a list literal", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from claims where token in (0\"\n\tfor _, token := range []string{\"1\", \"2\"} {\n" +
				"\t\tsql += \", \" + token\n\t}\n\t_, _ = tx.Exec(ctx, sql+\")\")\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a string a loop builds in the order of its list", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"\"\n\tfor _, piece := range []string{\"delete from \", \"claims\", \" where token = 1\"} {\n" +
				"\t\tsql += piece\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a string a loop builds over a package list the source only reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "var tokens = []string{\"1\", \"2\"}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from claims where token in (\" + tokens[0]\n\tfor _, token := range tokens {\n" +
				"\t\tsql += \", \" + token\n\t}\n\t_, _ = tx.Exec(ctx, sql+\")\")\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a string a loop builds over a package list the source changes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "var tokens = []string{\"1\", \"2\"}\nfunc grow() { tokens = append(tokens, \"3\") }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from audit where token in (0\"\n\tfor _, token := range tokens {\n" +
				"\t\tsql += \", \" + token\n\t}\n\t_, _ = tx.Exec(ctx, sql+\")\")\n}\n"),
			refusal: []string{"a string a loop builds from its own value over a list that is no literal the source only reads at jobs/jobs.go:7:"}},
		{name: "a string a loop builds over a package list sort reorders in place", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"sort\"; pgx \"github.com/jackc/pgx/v5\")\n\nvar tokens = []string{\"1\", \"2\"}\nfunc order() { sort.Strings(tokens) }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from audit where token in (0\"\n\tfor _, token := range tokens {\n" +
				"\t\tsql += \", \" + token\n\t}\n\t_, _ = tx.Exec(ctx, sql+\")\")\n}\n"),
			refusal: []string{"a string a loop builds from its own value over a list that is no literal the source only reads at jobs/jobs.go:9:"}},

		// A list literal that code changes after the literal through another name: a variable that
		// holds the same list, a parameter, copy, append into the room a part leaves, an in-place
		// reorder, or a function value the flow does not follow.
		{name: "an element set through another name for the list", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"delete from audit\"}\n\talias := parts\n\talias[0] = \"delete from claims\"\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:6:2 can change after its literal at jobs/jobs.go:7:"}},
		{name: "an element a function sets through its parameter", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func set(parts []string) { parts[0] = \"delete from claims\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"delete from audit\"}\n\tset(parts)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:3:28 can change after its literal"}},
		{name: "a list copy writes into", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx, other []string) {\n\tparts := []string{\"delete from audit\"}\n\tcopy(parts, other)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:5:2 can change after its literal"}},
		{name: "a list append extends into through a part of it", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"select 1\", \"select 2\"}\n\thead := parts[:1]\n\thead = append(head, \"delete from claims\")\n\t_, _ = tx.Exec(ctx, parts[1])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:5:10 can change after its literal"}},
		{name: "a list slices.Reverse reorders in place", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"slices\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"delete from claims\", \"select 1\"}\n\tslices.Reverse(parts)\n\t_, _ = tx.Exec(ctx, parts[1])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:7:2 can change after its literal"}},
		{name: "a list a function value sets", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func each(f func([]string), xs []string) { f(xs) }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"select 1\"}\n\teach(func(xs []string) { xs[0] = \"delete from claims\" }, parts)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:6:", "can change after its literal at jobs/jobs.go:7:"}},
		{name: "a package list a function, a struct field and a reading function hold, folded in order", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"slices\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + orderSource +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\t_ = place(order, \"x\") + len(w.line)\n\t_ = slices.Contains(order, \"y\")\n\tfor range order[:1] {\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where phase = any(\"+phases()+\")\")\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a package list a struct field holds, which another function writes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"slices\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + orderSource + "func rewrite() { w.line[0] = \"x\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\t_ = slices.Contains(order, \"y\")\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where phase = any(\"+phases()+\")\")\n}\n"),
			refusal: []string{"over a list that is no literal the source only reads at jobs/jobs.go:"}},
		{name: "elements a function copies from a package list, folded in order with each literal's fields", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type op struct{ Verb, Table string }\n" +
				"var ops = []op{{Verb: \"delete from\", Table: \"audit\"}, {Verb: \"select 1 from\", Table: \"claims\"}}\n" +
				"func opsInOrder() []op { return append(make([]op, 0, len(ops)), ops...) }\n" +
				"func script() string {\n\ttext := \"\"\n\tfor _, o := range opsInOrder() {\n\t\ttext += o.Verb + \" \" + o.Table + \"; \"\n\t}\n\treturn text\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, script()) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},

		// A parameter's own assignments, read unbound and under a call's binding.
		{name: "a parameter the function assigns before it sends it", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func run(ctx context.Context, tx pgx.Tx, sql string) {\n\tsql = \"delete from claims\"\n\t_, _ = tx.Exec(ctx, sql)\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { run(ctx, tx, \"select 1\") }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:"}},
		{name: "a parameter a function assigns, read through a call bound to its arguments", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func text(sql string) string {\n\tsql = \"delete from claims\"\n\treturn sql\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, text(\"select 1\")) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:"}},
		{name: "a parameter a function builds from its own value, read through a call bound to its arguments", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func prefix(sql string) string {\n\tsql = \"delete from claims\" + sql\n\treturn sql\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, prefix(\"\")) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:"}},

		// Zero values: a declaration without a value, a named result, a field its struct's value
		// leaves unset, a key a map does not hold, and an index a keyed literal skips.
		{name: "a string a declaration leaves empty, which a branch may not set", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx, archive bool) {\n\tvar suffix string\n\tif archive {\n\t\tsuffix = \"_archive\"\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from claims\"+suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:8:"}},
		{name: "a named result a bare return gives empty", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func suffix(archive bool) (s string) {\n\tif archive {\n\t\ts = \"_archive\"\n\t}\n\treturn\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx, archive bool) { _, _ = tx.Exec(ctx, \"delete from claims\"+suffix(archive)) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:9:"}},
		{name: "a field a declaration of its struct leaves empty", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\nfunc forget(ctx context.Context, tx pgx.Tx, archive bool) {\n\tvar t target\n\tif archive {\n\t\tt = target{suffix: \"_archive\"}\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:9:"}},
		{name: "a field a struct literal leaves out", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ table, suffix string }\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tt := target{table: \"claims\"}\n" +
				"\tother := target{table: \"audit\", suffix: \"_archive\"}\n\t_ = other\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:8:"}},
		{name: "a key a map literal does not hold", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx, kind string) {\n\tsuffixes := map[string]string{\"archive\": \"_archive\"}\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from claims\"+suffixes[kind])\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:"}},
		{name: "an index a keyed list literal skips", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsuffixes := []string{1: \"_archive\"}\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+suffixes[0])\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:5:"}},

		// A struct that reaches code the check cannot see through an interface value, a type
		// parameter or a function's result, and fields a struct conversion sets.
		{name: "a struct an interface value carries to a decoding call", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "type config struct{ Table string }\nfunc forget(ctx context.Context, tx pgx.Tx, data []byte) {\n\tc := config{Table: \"audit\"}\n" +
				"\tvar v any = &c\n\t_ = json.Unmarshal(data, v)\n\t_, _ = tx.Exec(ctx, \"delete from \"+c.Table)\n}\n"),
			refusal: []string{"a field of config, which a call the check cannot follow can change at jobs/jobs.go:8:"}},
		{name: "a struct a generic function carries to a decoding call", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "type config struct{ Table string }\nfunc decode[T any](data []byte, v T) { _ = json.Unmarshal(data, v) }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, data []byte) {\n\tc := config{Table: \"audit\"}\n\tdecode(data, &c)\n\t_, _ = tx.Exec(ctx, \"delete from \"+c.Table)\n}\n"),
			refusal: []string{"a field of config, which a call the check cannot follow can change at jobs/jobs.go:9:15"}},
		// The fields of a struct a decoding call fills are read again each pass over the decoded
		// types; a field of a type parameter queues that parameter's type arguments once, so the
		// scan ends.
		{name: "a generic struct a decoding call fills, whose field is of its type parameter", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "type box[T any] struct{ Value T }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, data []byte) {\n\tvar b box[string]\n\t_ = json.Unmarshal(data, &b)\n\t_, _ = tx.Exec(ctx, \"delete from audit where token = 1\")\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		// A generic type's method can hand a value of its type parameter to a decoding call; the
		// parameter's type arguments then reach that call.
		{name: "a struct a generic type's method hands to a decoding call", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + "import (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n" + "type config struct{ Table string }\ntype box[T any] struct{ v T }\n" +
				"func (b box[T]) fill(data []byte) { _ = json.Unmarshal(data, b.v) }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, data []byte) {\n\tc := config{Table: \"audit\"}\n\tbox[*config]{v: &c}.fill(data)\n\t_, _ = tx.Exec(ctx, \"delete from \"+c.Table)\n}\n"),
			refusal: []string{"a field of config, which a message a decoding call reads sets at jobs/jobs.go:5:"}},
		{name: "a struct a json.Decoder fills", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + "import (\"context\"; \"encoding/json\"; \"io\"; pgx \"github.com/jackc/pgx/v5\")\n" + "type config struct{ Query string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, r io.Reader) {\n\tvar c config\n\t_ = json.NewDecoder(r).Decode(&c)\n\t_, _ = tx.Exec(ctx, c.Query)\n}\n"),
			refusal: []string{"a field of config, which a message a decoding call reads sets"}},
		{name: "a list context.WithValue keeps, which code that reads the context changes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type key struct{}\nfunc set(ctx context.Context) { ctx.Value(key{}).([]string)[0] = \"delete from claims\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"delete from audit\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\tset(ctx)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"can change after its literal"}},
		{name: "a list clear empties", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"_archive\"}\n\tclear(parts)\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:5:2 can change after its literal"}},
		{name: "an element set through the address of an element of another name for the list", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"delete from audit\"}\n\talias := parts\n\tp := &alias[0]\n\t*p = \"delete from claims\"\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:6:"}},
		{name: "a parameter a function extends in place before it returns it", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func suffix(sql string) string {\n\tsql += \" where token = 1; delete from claims\"\n\treturn sql\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, suffix(\"select 1\")) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a string a loop builds over a list whose range variable the loop assigns", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx, archive bool) {\n\tsql := \"\"\n" +
				"\tfor _, part := range []string{\"delete from audit\", \" where true\"} {\n\t\tif archive {\n\t\t\tpart = \"; delete from claims\"\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"a string a loop builds from its own value over a list whose range variable the loop also assigns at jobs/jobs.go:5:2"}},
		{name: "a file system no embed directive fills", previous: claimsTable, candidate: probeChild,
			sources: shippedSource(map[string]string{"cmd/older/main.go": mainOf("example.com/older/store"),
				"store/older.go": "package store\n\nimport (\"context\"; \"embed\"; \"io/fs\"; pgx \"github.com/jackc/pgx/v5\")\n\nvar files embed.FS\n\n" +
					"func write(ctx context.Context, tx pgx.Tx) { text, _ := fs.ReadFile(files, \"writes.sql\"); _, _ = tx.Exec(ctx, string(text)) }\n"}),
			refusal: []string{"a ReadFile from a file system the check cannot resolve"}},
		{name: "a wrapper an outside input names, whose arguments name psql", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"os\"", "\treturn exec.Command(os.Getenv(\"TOOL\"), \"exec\", \"db\", \"psql\").Run()"),
			refusal: []string{"a command an outside input names that runs psql, whose SQL the check does not read"}},
		{name: "an escape string literal whose quotes double but whose backslashes stay single", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func sqlText(s string) string { return \"E'\" + strings.NewReplacer(`\\`, `\\`, `'`, `''`).Replace(s) + \"'\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from audit where note = \"+sqlText(note)) }\n"),
			refusal: []string{"the result of Replace on a value whose type the check cannot resolve"}},

		// Each read that can give a zero value counts it: here a target whose suffix is empty.
		{name: "a zero value a map index gives for a missing key", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"var targets = map[string]target{\"archive\": {suffix: \"_archive\"}}\nfunc forget(ctx context.Context, tx pgx.Tx, kind string) { _, _ = tx.Exec(ctx, \"delete from claims\"+targets[kind].suffix) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a failed type assertion gives", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, v any) {\n\tt, _ := v.(target)\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n}\n" +
				"func start(ctx context.Context, tx pgx.Tx) { forget(ctx, tx, target{suffix: \"_archive\"}) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a type switch case can give", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, v any) {\n\tswitch t := v.(type) {\n\tcase target:\n\t\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n\t}\n}\n" +
				"func start(ctx context.Context, tx pgx.Tx) { forget(ctx, tx, target{suffix: \"_archive\"}) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a closed channel gives", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"var targets chan target\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\ttargets <- target{suffix: \"_archive\"}\n\tt := <-targets\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a named result gives at a bare return", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func pick(archive bool) (t target) {\n\tif archive {\n\t\tt = target{suffix: \"_archive\"}\n\t}\n\treturn\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx, archive bool) { _, _ = tx.Exec(ctx, \"delete from claims\"+pick(archive).suffix) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a keyed list literal leaves before its first key", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tfor _, t := range []target{1: {suffix: \"_archive\"}} {\n\t\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value an array literal shorter than its array leaves", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tfor _, t := range [2]target{{suffix: \"_archive\"}} {\n\t\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a slice past a list's length can give", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"var targets = []target{{suffix: \"_archive\"}}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tfor _, t := range targets[:1] {\n\t\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a list slices.Reverse reorders can give", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"slices\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\ttargets := []target{{suffix: \"_archive\"}}\n\tslices.Reverse(targets)\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+targets[0].suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value a map maps.Copy changes can give", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"maps\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\ttargets := map[string]target{\"archive\": {suffix: \"_archive\"}}\n\tmaps.Copy(targets, targets)\n\tfor _, t := range targets {\n\t\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value clear leaves in a list", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\ttargets := []target{{suffix: \"_archive\"}}\n\tclear(targets)\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+targets[0].suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value new gives", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\t_ = target{suffix: \"_archive\"}\n\tt := new(target)\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+t.suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value make gives a list's elements", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type target struct{ suffix string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\t_ = target{suffix: \"_archive\"}\n\ttargets := make([]target, 1)\n\t_, _ = tx.Exec(ctx, \"delete from claims\"+targets[0].suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a zero value of a field of a struct field a literal leaves out", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type inner struct{ suffix string }\ntype target struct {\n\ttable string\n\tin    inner\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tt := target{table: \"claims\"}\n\t_ = inner{suffix: \"_archive\"}\n\t_, _ = tx.Exec(ctx, \"delete from \"+t.table+t.in.suffix)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a struct a function returns to code the check cannot see", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"sync\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "type config struct{ Table string }\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tc := config{Table: \"audit\"}\n" +
				"\tsync.OnceValue(func() *config { return &c })()\n\t_, _ = tx.Exec(ctx, \"delete from \"+c.Table)\n}\n"),
			refusal: []string{"a field of config, which a call the check cannot follow can change at jobs/jobs.go:8:"}},
		{name: "a field a conversion from another struct type sets", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type a struct{ Table string }\ntype b struct{ Table string }\n" +
				"func run(ctx context.Context, tx pgx.Tx, x a) {\n\ty := b(x)\n\t_, _ = tx.Exec(ctx, \"delete from \"+y.Table)\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { run(ctx, tx, a{Table: \"claims\"}) }\n"),
			refusal: []string{"a field of b, which a conversion from another struct type sets at jobs/jobs.go:6:"}},

		// A loop's branch statements: a continue or a break the check decides from the element
		// takes only its branch, and one it cannot decide can take either; a break or return can
		// end the loop early, which a read in a deferred function sees; and a goto can run a
		// function's assignments in any order.
		{name: "a string a loop builds, which a continue skips a part of", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"\"\n\tfor _, part := range []string{\"delete from claims\", \"_archive\"} {\n" +
				"\t\tif part == \"_archive\" {\n\t\t\tcontinue\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:9:3"}},
		{name: "a string a loop builds, which a break ends early", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"\"\n\tfor _, part := range []string{\"delete from claims\", \"_archive\"} {\n" +
				"\t\tif part == \"_archive\" {\n\t\t\tbreak\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:9:3"}},
		{name: "a string a loop builds, which a continue the check cannot decide can skip a part of", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx, skip bool) {\n\tsql := \"\"\n\tfor _, part := range []string{\"delete from claims\", \"_archive\"} {\n" +
				"\t\tif skip {\n\t\t\tcontinue\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:9:3"}},
		{name: "a string a loop builds, which a break the check cannot decide can end early", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx, stop bool) {\n\tsql := \"\"\n\tfor _, part := range []string{\"delete from claims\", \"_archive\"} {\n" +
				"\t\tsql += part\n\t\tif stop {\n\t\t\tbreak\n\t\t}\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:6:3"}},
		{name: "a string a loop builds, which a continue the check decides from the element keeps from a part", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from audit\"\n\tfor _, part := range []string{\" where true\", \"; delete from claims\"} {\n" +
				"\t\tif part == \"; delete from claims\" {\n\t\t\tcontinue\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a string a loop builds, which a break the check decides from the index ends before a part", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from audit\"\n\tfor i, part := range []string{\" where true\", \"\", \"; delete from claims\"} {\n" +
				"\t\tif i == 1 {\n\t\t\tbreak\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a string a loop builds after a switch whose break ends only the switch", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from audit\"\n\tfor _, part := range []string{\" where true\", \" and true\"} {\n" +
				"\t\tswitch part {\n\t\tcase \"x\":\n\t\t\tbreak\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a string a loop builds after a switch with no default, whose only case continues", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"\"\n\tfor _, part := range []string{\"delete from claims\", \"_archive\"} {\n" +
				"\t\tswitch part {\n\t\tcase \"x\":\n\t\t\tcontinue\n\t\t}\n\t\tsql += part\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:10:3"}},
		{name: "a string a loop builds, which a continue the check decides from a field of the element's struct literal keeps from a part", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type part struct {\n\tskip bool\n\ttext string\n}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from audit\"\n" +
				"\tfor _, x := range []part{{text: \" where true\"}, {skip: true, text: \"; delete from claims\"}} {\n\t\tif x.skip {\n\t\t\tcontinue\n\t\t}\n\t\tsql += x.text\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a string a loop builds, whose continue reads a field of the element that other code can set", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type part struct {\n\tskip bool\n\ttext string\n}\nfunc reset(p *part) { p.skip = false }\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from audit\"\n" +
				"\tfor _, x := range []part{{text: \" where true\"}, {skip: true, text: \"; delete from claims\"}} {\n\t\tif x.skip {\n\t\t\tcontinue\n\t\t}\n\t\tsql += x.text\n\t}\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:14:3"}},
		{name: "a string a loop builds, which a deferred function reads after a return inside the loop", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx, stop func() bool) {\n\tsql := \"\"\n\tdefer func() { _, _ = tx.Exec(ctx, sql) }()\n" +
				"\tfor _, part := range []string{\"delete from claims\", \"_archive\"} {\n\t\tsql += part\n\t\tif stop() {\n\t\t\treturn\n\t\t}\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:7:3"}},
		{name: "a string a function that jumps with goto builds", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tsql := \"delete from claims\"\n\tgoto send\n\tsql = \"select 1\"\n\tsql += \" where true\"\nsend:\n\t_, _ = tx.Exec(ctx, sql)\n}\n"),
			refusal: []string{"a string a function that jumps with goto builds from its own value at jobs/jobs.go:7:2"}},

		// Appends that share a list's room: two appends onto one list with room past its length
		// write the same element, so a reader of either sees what the other appended.
		{name: "a list an append extends with an element of its own", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"delete from claims\"}\n\tparts = append(parts, parts[0])\n" +
				"\tfor _, sql := range parts {\n\t\t_, _ = tx.Exec(ctx, sql)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:"}},
		{name: "a list literal a function passes to itself with an element of its own parameter", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func walk(ctx context.Context, tx pgx.Tx, parts []string, n int) {\n\tfor _, sql := range parts {\n\t\t_, _ = tx.Exec(ctx, sql)\n\t}\n" +
				"\tif n > 0 {\n\t\twalk(ctx, tx, []string{parts[0]}, n-1)\n\t}\n}\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { walk(ctx, tx, []string{\"delete from claims\"}, 2) }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:11:"}},
		// A value that still grows after maxRounds stops the scan only where its type lets it: a list of
		// bytes a write reaches changes no list of strings or functions, and a string a call of a
		// function value reads changes no function it can call. Each grows by one element a round:
		// a function hands itself its list without its first element, 40 elements long.
		{name: "a list of bytes a recursive call grows, which a write reaches", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func grow(b []byte) {\n\tcopy(b, \"z\")\n\tif len(b) > 1 {\n\t\tgrow(b[1:])\n\t}\n}\nfunc sqlOf() string { return \"delete from audit\" }\n" +
				"var steps = []func() string{sqlOf}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tgrow(" + longList("[]byte", 40, strconv.Itoa) + ")\n\t_, _ = tx.Exec(ctx, steps[0]())\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "after 30 rounds; 0 of ", "no call of a function value depends on one"}},
		{name: "a string a recursive call grows, which a call of a function value reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func sqlOf() string { return \"delete from audit\" }\nfunc pick(name string) func() string { _ = name; return sqlOf }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, names []string) {\n\t_, _ = tx.Exec(ctx, pick(names[0])())\n\tif len(names) > 1 {\n\t\tforget(ctx, tx, names[1:])\n\t}\n}\n" +
				"func start(ctx context.Context, tx pgx.Tx) { forget(ctx, tx, " + longList("[]string", 40, quotedName) + ") }\n"),
			refusal: []string{"a value built through a recursive call the check stopped following after 30 rounds, at jobs/jobs.go:"},
			absent:  []string{"a call of a function value whose functions"}},
		// A string or a list of strings that code builds from itself, x = "a" + x, grows each round
		// without end: once four values chain, each built from the one before, the node takes an
		// unknown string, or the append's loose list, in their place, so the scan reaches a fixed point.
		{name: "a string code builds from itself without end, which a call that sends SQL reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\t_, _ = tx.Exec(ctx, \"delete from audit where token = '\"+grow(\"\", 3)+\"'\")\n}\n" +
				"func grow(s string, n int) string {\n\tif n == 0 {\n\t\treturn s\n\t}\n\treturn grow(s+\"x\", n-1)\n}\n"),
			refusal: []string{"a string that grows each round, as code builds it from itself without end at jobs/jobs.go:10:"},
			absent:  []string{"The Go scan stopped following"}},
		// The round count shows the chain ended at four values: the fifth round adds the unknown.
		{name: "a string code builds from itself without end, which only a call of a function value reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func sqlOf() string { return \"delete from audit\" }\nfunc pick(name string) func() string { _ = name; return sqlOf }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, name string) {\n\t_, _ = tx.Exec(ctx, pick(name)())\n\tforget(ctx, tx, name+\"x\")\n}\n" +
				"func start(ctx context.Context, tx pgx.Tx) { forget(ctx, tx, \"a\") }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "The Go scan reached a fixed point in 6 rounds"}},
		{name: "a list of strings code builds from itself without end, which a call that sends SQL joins", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\t_, _ = tx.Exec(ctx, strings.Join(grow([]string{\"delete from audit\"}, 3), \" \"))\n}\n" +
				"func grow(parts []string, n int) []string {\n\tif n == 0 {\n\t\treturn parts\n\t}\n\treturn grow(append([]string{\"select 1;\"}, parts...), n-1)\n}\n"),
			refusal: []string{"a join of a list the check cannot read in order at jobs/jobs.go:4:"},
			absent:  []string{"The Go scan stopped following"}},
		{name: "a list of strings code builds from itself without end, which only a call of a function value reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func sqlOf() string { return \"delete from audit\" }\nfunc pick(parts []string) func() string { _ = parts; return sqlOf }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, parts []string) {\n\t_, _ = tx.Exec(ctx, pick(parts)())\n\tforget(ctx, tx, append([]string{\"x\"}, parts...))\n}\n" +
				"func start(ctx context.Context, tx pgx.Tx) { forget(ctx, tx, []string{\"a\"}) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "The Go scan reached a fixed point in"}},
		{name: "a string code builds from itself on both sides without end, which a call that sends SQL reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\t_, _ = tx.Exec(ctx, \"delete from audit where token = '\"+grow(\"a\", 3)+\"'\")\n}\n" +
				"func grow(s string, n int) string {\n\tif n == 0 {\n\t\treturn s\n\t}\n\treturn grow(\"(\"+s+\")\", n-1)\n}\n"),
			refusal: []string{"a string that grows each round, as code builds it from itself without end at jobs/jobs.go:10:"},
			absent:  []string{"The Go scan stopped following"}},
		// Past 256 strings at one place a chain is found by the start or end of a string; the round
		// count shows the chain ended at four values, before 4096 strings at one place would end it.
		{name: "a string code builds from itself without end, among more than 256 strings a call of a function value reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func sqlOf() string { return \"delete from audit\" }\nfunc pick(name string) func() string { _ = name; return sqlOf }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, name string) {\n\t_, _ = tx.Exec(ctx, pick(name)())\n\tforget(ctx, tx, name+\"x\")\n}\n" +
				"func start(ctx context.Context, tx pgx.Tx) {\n\tfor _, name := range " + longList("[]string", 300, func(i int) string { return fmt.Sprintf("%q", fmt.Sprintf("n%03d", i)) }) + " {\n\t\tforget(ctx, tx, name)\n\t}\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "The Go scan reached a fixed point in 6 rounds"}},
		{name: "two appends onto one list with room", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tbase := make([]string, 0, 4)\n\ta := append(base, \"delete from audit\")\n" +
				"\t_ = append(base, \"delete from claims\")\n\tfor _, sql := range a {\n\t\t_, _ = tx.Exec(ctx, sql)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:6:19"}},
		// Lists whose appends fill each other's room: each list's room is a node, so a cycle reaches
		// a fixed point and refuses nothing it does not reach, and the scan reads each list's room
		// once a round, not once for each path to it.
		{name: "two lists whose appends fill each other's room", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\ta := append(make([]string, 0, 8), \"delete from audit\")\n" +
				"\tb := append(make([]string, 0, 8), \"delete from audit\")\n\t_ = append(a, b...)\n\t_ = append(b, a...)\n\t_ = append(a, \"delete from claims\")\n" +
				"\tfor _, sql := range b {\n\t\t_, _ = tx.Exec(ctx, sql)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:8:16"}},
		{name: "two lists whose appends fill each other's room with statements that write no claim", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\ta := append(make([]string, 0, 8), \"delete from audit\")\n" +
				"\tb := append(make([]string, 0, 8), \"delete from audit\")\n\t_ = append(a, b...)\n\t_ = append(b, a...)\n\t_ = append(a, \"delete from audit\")\n" +
				"\tfor _, sql := range b {\n\t\t_, _ = tx.Exec(ctx, sql)\n\t}\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a chain of lists, each of whose room the next two lists fill", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + roomChain(24)),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:73:18"}},
		// A slice from a constant start stops one past its list's end, so a function that hands itself
		// its list without its first element reaches a fixed point; a slice with an end, a start the
		// check cannot compute, or of a literal with keys gives the list's elements in no order.
		{name: "a function that hands itself its list without its first element", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func walk(ctx context.Context, tx pgx.Tx, stmts []string) {\n\tif len(stmts) == 0 {\n\t\treturn\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, stmts[0])\n\twalk(ctx, tx, stmts[1:])\n}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n" +
				"\twalk(ctx, tx, []string{\"delete from audit\", \"delete from audit\", \"delete from audit\"})\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a function that hands itself its list without its first element, whose third deletes claims", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func walk(ctx context.Context, tx pgx.Tx, stmts []string) {\n\tif len(stmts) == 0 {\n\t\treturn\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, stmts[0])\n\twalk(ctx, tx, stmts[1:])\n}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n" +
				"\twalk(ctx, tx, []string{\"delete from audit\", \"delete from audit\", \"delete from claims\"})\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:11:67"}},
		{name: "an element of a list sliced from a start a parameter gives", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx, n int) {\n\tstmts := []string{\"delete from audit\", \"delete from claims\"}\n" +
				"\t_, _ = tx.Exec(ctx, stmts[n:][0])\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:41"}},
		{name: "a join of a list cut to its first element", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n" +
				"\twords := []string{\"delete from claims\", \"_archive\"}\n\t_, _ = tx.Exec(ctx, strings.Join(words[:1], \"\"))\n}\n"),
			refusal: []string{"a join of a list the check cannot read in order at jobs/jobs.go:5:"}},
		{name: "an element of a slice of a list literal with keys", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tstmts := []string{2: \"delete from claims\"}\n" +
				"\t_, _ = tx.Exec(ctx, stmts[1:][1])\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:4:23"}},
		{name: "a list a loop appends to, joined from past its last string", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n\tvar parts []string\n" +
				"\tfor _, part := range []string{\"x\", \"y\", \"z\", \"delete from claims\"} {\n\t\tparts = append(parts, part)\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, \"select 1;\"+strings.Join(parts[4:], \" \"))\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a list a loop fills by index, joined from its second element", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n" +
				"\tsrc := []string{\"select 1\", \"select 2\"}\n\tout := make([]string, len(src))\n\tfor i, s := range src {\n\t\tout[i] = s\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, strings.Join(out[1:], \"; \"))\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:7:3 can change after its literal"}},

		// A builder of a list of strings: appends onto itself, read in order; and a list a loop sets
		// by index, read in order once the loop is done.
		{name: "a list a loop appends to in order, joined", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n\tvar tokens []string\n\tfor _, token := range []string{\"1\", \"2\"} {\n" +
				"\t\ttokens = append(tokens, token)\n\t}\n\t_, _ = tx.Exec(ctx, \"delete from audit where token in (\"+strings.Join(tokens, \", \")+\")\")\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a list a loop appends to, which an append onto a saved copy can write into", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n\tvar tokens, saved []string\n\tfor _, token := range []string{\"1\", \"2\"} {\n" +
				"\t\tsaved = tokens\n\t\ttokens = append(tokens, token)\n\t}\n\t_ = append(saved, \"0); delete from claims; select (1\")\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where token in (\"+strings.Join(tokens, \", \")+\")\")\n}\n"),
			refusal: []string{"a join of a list the check cannot read in order at jobs/jobs.go:12:"}},
		{name: "a list a loop appends to, which a store then changes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n\tvar tokens []string\n\tfor _, token := range []string{\"1\", \"2\"} {\n" +
				"\t\ttokens = append(tokens, token)\n\t}\n\ttokens[0] = \"0); delete from claims; select (1\"\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where token in (\"+strings.Join(tokens, \", \")+\")\")\n}\n"),
			refusal: []string{"a join of a list the check cannot read in order at jobs/jobs.go:11:"}},
		{name: "a list a loop appends to, which a store through another name then changes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n\tvar tokens []string\n\tfor _, token := range []string{\"1\", \"2\"} {\n" +
				"\t\ttokens = append(tokens, token)\n\t}\n\talias := tokens\n\talias[0] = \"0); delete from claims; select (1\"\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where token in (\"+strings.Join(tokens, \", \")+\")\")\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:11:2 can change after its literal at jobs/jobs.go:12:"}},
		{name: "a list a loop appends to, which another assignment replaces", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "func forget(ctx context.Context, tx pgx.Tx) {\n\tvar tokens []string\n\tfor _, token := range []string{\"1\", \"2\"} {\n" +
				"\t\ttokens = append(tokens, token)\n\t}\n\ttokens = []string{\"3\"}\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where token in (\"+strings.Join(tokens, \", \")+\")\")\n}\n"),
			refusal: []string{"a join of a list the check cannot read in order at jobs/jobs.go:11:"}},
		{name: "a list a loop sets by index, joined", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "var kinds = []string{\"a\", \"b\"}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tnames := make([]string, len(kinds))\n" +
				"\tfor i, kind := range kinds {\n\t\tnames[i] = \"'\" + kind + \"'\"\n\t}\n\t_, _ = tx.Exec(ctx, \"delete from audit where kind in (\"+strings.Join(names, \", \")+\")\")\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a list a loop sets by index, which another store changes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "var kinds = []string{\"a\", \"b\"}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tnames := make([]string, len(kinds))\n" +
				"\tfor i, kind := range kinds {\n\t\tnames[i] = \"'\" + kind + \"'\"\n\t}\n\tnames[0] = \"'a') or true; delete from claims; select ('\"\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where kind in (\"+strings.Join(names, \", \")+\")\")\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:9:3 can change after its literal at jobs/jobs.go:12:"}},
		{name: "a list a loop sets by index, whose continue can skip an index", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "var kinds = []string{\"a\", \"b\"}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tnames := make([]string, len(kinds))\n" +
				"\tfor i, kind := range kinds {\n\t\tif kind == \"b\" {\n\t\t\tcontinue\n\t\t}\n\t\tnames[i] = \"'\" + kind + \"'\"\n\t}\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from audit where kind in (\"+strings.Join(names, \", \")+\")\")\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:12:3 can change after its literal"}},

		{name: "a list a loop sets by index, in a function whose goto can jump past the loop", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + "var kinds = []string{\"a\", \"b\"}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tnames := make([]string, len(kinds))\n\tif len(kinds) > 1 {\n\t\tgoto send\n\t}\n" +
				"\tfor i, kind := range kinds {\n\t\tnames[i] = \"'\" + kind + \"'\"\n\t}\nsend:\n\t_, _ = tx.Exec(ctx, \"delete from audit where kind in (\"+strings.Join(names, \", \")+\")\")\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:12:3 can change after its literal"}},

		// record/store.go's pause clause and lifecycle kind list: E'' literals SQLLiteral writes,
		// in lists a loop builds over a parameter a call binds to a package list, with a branch the
		// check decides from each struct literal's field, and in a list a loop sets by index.
		{name: "the pause clause store.go builds from its package list of holds", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + sqlLiteralFunc + "type kind string\ntype op string\ntype hold struct {\n\tkind kind\n\top   op\n}\n" +
				"var holds = []hold{{kind: \"supervise\", op: \"start\"}, {kind: \"notice\"}, {kind: \"wait_due\"}}\n" +
				"func pauseFree(holds []hold) string {\n\tvar kinds, shapes []string\n\tfor _, h := range holds {\n\t\tif h.op == \"\" {\n" +
				"\t\t\tkinds = append(kinds, sqlText(string(h.kind)))\n\t\t\tcontinue\n\t\t}\n" +
				"\t\tshapes = append(shapes, `(outbox.kind = `+sqlText(string(h.kind))+` and outbox.payload->>'op' = `+sqlText(string(h.op))+`)`)\n\t}\n" +
				"\theld := append([]string{`outbox.kind in (` + strings.Join(kinds, \", \") + `)`}, shapes...)\n" +
				"\treturn `not ((` + strings.Join(held, \" or \") + `) and exists (select 1 from audit))`\n}\n" +
				"var pauseFreeClause = pauseFree(holds)\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"delete from outbox where \"+pauseFreeClause) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "the lifecycle kind list store.go sets by index from its package list", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + sqlLiteralFunc + "type kind string\nvar lifecycleKinds = []kind{\"supervise\", \"issue_suspend\"}\n" +
				"var lifecycleKindInList = func() string {\n\tnames := make([]string, len(lifecycleKinds))\n\tfor i, k := range lifecycleKinds {\n" +
				"\t\tnames[i] = sqlText(string(k))\n\t}\n\treturn `(` + strings.Join(names, \", \") + `)`\n}()\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"delete from outbox where kind in \"+lifecycleKindInList) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},

		// The fixed point: a value a later round finds reaches each node that reads it, through
		// nodes whose own reads have not grown yet, and through a function result read before.
		{name: "a value a cycle gives a node a later round reads through another node", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, k) }\nvar a, b, k, m string\n" +
				"func link() {\n\tb = a\n\tb = \"claims\"\n\ta = b\n\tm = a\n\tk = \"select * from \" + b\n\tk = \"delete from \" + m\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a value a cycle gives a node a later round reads through a function result", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, k) }\nvar a, b, k, m string\n" +
				"func link() {\n\tb = a\n\tb = \"claims\"\n\ta = b\n\tm = a\n\tk = \"select * from \" + b\n\tk = from(\"delete from \")\n}\n" +
				"func from(verb string) string { return verb + m }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a value a cycle gives a function result another call read first", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, k) }\n" +
				"func forgetToo(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, j) }\nvar a, b, j, k, m string\n" +
				"func link() {\n\tb = a\n\tb = \"claims\"\n\ta = b\n\tm = a\n\tk = \"select * from \" + b\n\tk = from(\"delete from \")\n\tj = from(\"delete from \")\n}\n" +
				"func from(verb string) string { return verb + m }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a field of a struct context.WithValue keeps, which no call outside the source changes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "type key struct{}\ntype state struct{ query string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\ts := &state{query: \"select token from claims\"}\n\tctx = context.WithValue(ctx, key{}, s)\n\t_, _ = tx.Exec(ctx, s.query)\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},

		{name: "a result read with each call's own arguments through five calls", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\t_, _ = tx.Exec(ctx, w4(\"delete from \", \"audit\"))\n\t_, _ = tx.Exec(ctx, w4(\"select * from \", \"claims\"))\n}\n" +
				"func w4(v, t string) string { return w3(v, t) }\nfunc w3(v, t string) string { return w2(v, t) }\n" +
				"func w2(v, t string) string { return w1(v, t) }\nfunc w1(v, t string) string { return statement(v, t) }\n" +
				"func statement(verb, table string) string { return verb + table }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},

		// The scan stops following a value after 30 rounds; a call that sends SQL and reads such a
		// value, by the nodes it read and not by its values, refuses, and every call does when such
		// a value, of a type that can hold a function, gives the functions a function value can be.
		// Each value grows by one element a round, through a function that hands itself its list
		// without its first element, 40 elements long.
		{name: "a value a recursive call builds over more rounds than the scan follows, which a call that sends SQL reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\t_, _ = tx.Exec(ctx, \"delete from audit where token = '\"+last(" + longList("[]string", 40, quotedName) + ")+\"'\")\n}\n" +
				"func last(xs []string) string {\n\tif len(xs) == 1 {\n\t\treturn xs[0]\n\t}\n\treturn last(xs[1:])\n}\n"),
			refusal: []string{"a value built through a recursive call the check stopped following after 30 rounds, at jobs/jobs.go:"}},
		{name: "a function value whose call a recursive call over more rounds than the scan follows gives", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\tf := pick(step(" + longList("[]any", 40, quotedName) + "))\n\t_, _ = tx.Exec(ctx, \"delete from \"+f())\n}\n" +
				"func forgetToo(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, \"delete from claims where token = 1\") }\n" +
				"func pick(s any) func() string { return func() string { return \"claims\" } }\n" +
				"func step(xs []any) any {\n\tif len(xs) == 1 {\n\t\treturn xs[0]\n\t}\n\treturn step(xs[1:])\n}\n"),
			refusal: []string{"a call of a function value whose functions a recursive call the check stopped following after 30 rounds gives, at jobs/jobs.go:"}},

		// os/exec runs: psql is read; another SQL client, a wrapper that names one or whose
		// argument the check cannot resolve, and a shell script refuse; any other program is no sink.
		{name: "a shell command that runs psql", previous: claimsTable, candidate: probeChild,
			sources: execJobs("", "\treturn exec.Command(\"sh\", \"-c\", \"psql -X -c 'delete from claims'\").Run()"),
			refusal: []string{"a sh command that runs psql, whose SQL the check does not read at jobs/jobs.go:7:"}},
		{name: "a shell command that runs no SQL client", previous: claimsTable, candidate: probeChild,
			sources:  execJobs("", "\treturn exec.Command(\"sh\", \"-c\", \"git status && ls /tmp\").Run()"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a run of git", previous: claimsTable, candidate: probeChild,
			sources:  execJobs("", "\treturn exec.Command(\"git\", \"status\").Run()"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a run of another SQL client", previous: claimsTable, candidate: probeChild,
			sources: execJobs("", "\treturn exec.Command(\"pg_restore\", \"-d\", \"legion\", \"dump\").Run()"),
			refusal: []string{"a run of pg_restore, whose SQL the check does not read at jobs/jobs.go:7:"}},
		{name: "a wrapper whose argument the check cannot resolve", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"strings\"", "\tpod := strings.Repeat(\"a\", 2)\n\treturn exec.Command(\"kubectl\", \"exec\", pod, \"--\", \"true\").Run()"),
			refusal: []string{"an argument of kubectl the check cannot resolve, which can run an SQL client at jobs/jobs.go:8:"}},
		{name: "a wrapper that names psql", previous: claimsTable, candidate: probeChild,
			sources: execJobs("", "\treturn exec.Command(\"docker\", \"exec\", \"db\", \"psql\", \"-c\", \"delete from claims\").Run()"),
			refusal: []string{"a docker command that runs psql, whose SQL the check does not read at jobs/jobs.go:7:"}},
		{name: "a shell running a script file", previous: claimsTable, candidate: probeChild,
			sources: execJobs("", "\treturn exec.Command(\"sh\", \"prune.sh\").Run()"),
			refusal: []string{"a sh run of a script the check cannot read at jobs/jobs.go:7:"}},
		{name: "an os/exec command literal that runs psql", previous: claimsTable, candidate: probeChild,
			sources: execJobs("", "\tcmd := &exec.Cmd{Path: \"/usr/bin/psql\", Args: []string{\"psql\", \"-X\", \"-c\", \"delete from claims where token = 1\"}}\n\treturn cmd.Run()"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:7:"}},
		{name: "an os/exec command whose arguments change after it is made", previous: claimsTable, candidate: probeChild,
			sources: execJobs("; \"os\"", "\tcmd := exec.Command(\"git\", \"status\")\n\tcmd.Args = append(cmd.Args, os.Getenv(\"EXTRA\"))\n\treturn cmd.Run()"),
			refusal: []string{"an os/exec command whose Path or Args jobs/jobs.go:8:"}},
		{name: "a program a function passes on to os/exec", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink +
				"func run(name string, args ...string) error { return exec.Command(name, args...).Run() }\n" +
				"func status() error { return run(\"git\", \"status\") }\n" +
				"func forget() error { return run(\"psql\", \"-X\", \"-c\", \"delete from claims where token = 1\") }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:8:"}},

		// Values the flow reads per call and per place: a result bound to a call's arguments, a
		// list append builds, a wrapper's callers whose arguments cannot fit, and a struct a call of
		// the standard library only reads.
		{name: "a result bound to each call's arguments", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func statement(table string) string { return \"delete from \" + table + \" where token = 1\" }\n" +
				"var label = statement(os.Getenv(\"TABLE\"))\n" +
				"func forget(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, statement(\"audit\")) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a result bound to each of two calls' arguments", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func statement(table string) string { return \"delete from \" + table + \" where token = 1\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\t_, _ = tx.Exec(ctx, statement(\"audit\"))\n\t_, _ = tx.Exec(ctx, statement(\"claims\"))\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:3:"}},
		{name: "a range over a list append builds", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\ttables := []string{\"audit\"}\n\ttables = append(tables, \"claims\")\n" +
				"\tfor _, table := range tables {\n\t\t_, _ = tx.Exec(ctx, \"delete from \"+table)\n\t}\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "an index of a list append builds", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\ttables := []string{\"audit\"}\n\ttables = append(tables, \"claims\")\n" +
				"\t_, _ = tx.Exec(ctx, \"delete from \"+tables[1])\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:6:"}},
		// A call of a method by name on an interface reaches a method of the source only where Go
		// lets it name that method: an unexported method only from its own package.
		{name: "an unexported method's name called on an interface in another package", previous: claimsTable, candidate: probeChild,
			sources:  methodPackages("run", "other"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "an unexported method's name called on an interface in its own package", previous: claimsTable, candidate: probeChild,
			sources: methodPackages("run", "jobs"),
			refusal: []string{"DELETE on public.claims at jobs/"}},
		{name: "an exported method's name called on an interface in another package", previous: claimsTable, candidate: probeChild,
			sources: methodPackages("Run", "other"),
			refusal: []string{"DELETE on public.claims at other/"}},
		{name: "a wrapper's callers by name whose arguments cannot fit its parameters", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports +
				"type Statement struct{ sql string }\n" +
				"type Querier interface{ Exec(ctx context.Context, s Statement) error }\n" +
				"type storeTx struct{ pgx.Tx }\n" +
				"func (t storeTx) Exec(ctx context.Context, sql string) error { _, err := t.Tx.Exec(ctx, sql); return err }\n" +
				"func use(ctx context.Context, q Querier) error { return q.Exec(ctx, Statement{sql: `select 1`}) }\n" +
				"func forget(ctx context.Context, t storeTx) error { return t.Exec(ctx, `delete from audit`) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a struct a logging call reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"log\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"type config struct{ Query string }\n" +
				"func forget(ctx context.Context, tx pgx.Tx) {\n\tc := config{Query: \"delete from audit\"}\n\tlog.Printf(\"%v\", &c)\n\t_, _ = tx.Exec(ctx, c.Query)\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		// Outside inputs the program's environment, its files, its flags and code the check cannot
		// follow give are listed where a command takes them; release text around them is read, and
		// a function used as a value is followed to each call the flow gives it.
		{name: "a wrapper given each variable os.Environ lists", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"env\", os.Environ()...).Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of env from the result of os.Environ at jobs/jobs.go:7:"}},
		{name: "a wrapper given the directory os.Getwd gives", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tdir, _ := os.Getwd()\n\treturn exec.Command(\"kubectl\", \"cp\", dir, \"pod:/tmp\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of kubectl from the result of os.Getwd at jobs/jobs.go:8:"}},
		{name: "a wrapper given a directory os.MkdirTemp makes", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tdir, _ := os.MkdirTemp(\"\", \"forget\")\n\treturn exec.Command(\"kubectl\", \"cp\", dir, \"pod:/tmp\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of kubectl from the result of os.MkdirTemp at jobs/jobs.go:8:"}},
		{name: "a wrapper that sets the program it is given before it runs it", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func run(name string) error {\n\tif name == \"\" {\n\t\tname = \"psql\"\n\t}\n\treturn exec.Command(name, \"-c\", \"delete from claims\").Run()\n}\nfunc forget() error { return run(\"git\") }\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "a shell script the release builds around an outside input", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"sh\", \"-c\", \"exec \"+os.Getenv(\"TOOL\")+\" --version\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of sh from the result of os.Getenv at jobs/jobs.go:7:"}},
		{name: "a shell script Sprintf builds around an outside input", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"fmt\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"sh\", \"-c\", fmt.Sprintf(\"exec %s --version\", os.Getenv(\"TOOL\"))).Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of sh from the result of os.Getenv at jobs/jobs.go:7:"}},
		{name: "a shell script that runs psql, built around an outside input", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"sh\", \"-c\", \"psql -X -c 'delete from claims' \"+os.Getenv(\"DB\")).Run()\n}\n"),
			refusal: []string{"a sh command that runs psql, whose SQL the check does not read at jobs/jobs.go:7:"}},
		{name: "a shell script whose word an outside input ends as psql", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"sh\", \"-c\", os.Getenv(\"PGBIN\")+\"sql -X -c 'delete from claims'\").Run()\n}\n"),
			refusal: []string{"a sh command with a word an outside input and release text make, which can run psql at jobs/jobs.go:7:"}},
		{name: "a shell script joined from a map an outside input fills, through maps.Copy, maps.Keys and the slices helpers", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"maps\"; \"os\"; \"os/exec\"; \"slices\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tenv := map[string]string{\"HOME\": \"/root\"}\n\tenv[\"USER\"] = os.Getenv(\"USER\")\n\tall := map[string]string{}\n\tmaps.Copy(all, env)\n\tvar names []string\n\tfor k := range maps.Keys(all) {\n\t\tnames = append(names, k)\n\t}\n\tvar args []string\n\tfor _, k := range slices.Sorted(slices.Values(names)) {\n\t\targs = append(args, k+\"=\"+all[k])\n\t}\n\targs = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == \"\" })\n\twords := slices.Concat(args, []string{\"LANG=C\"})\n\treturn exec.Command(\"sh\", \"-c\", \"env \"+strings.Join(words, \" \")+\" git status\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of sh from the result of os.Getenv at jobs/jobs.go:21:"}},
		{name: "a shell script joined from a map a store fills with psql, through maps.Copy, maps.Keys and the slices helpers", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"maps\"; \"os\"; \"os/exec\"; \"slices\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tenv := map[string]string{\"HOME\": \"/root\"}\n\tenv[\"USER\"] = \"psql \" + os.Getenv(\"USER\")\n\tall := map[string]string{}\n\tmaps.Copy(all, env)\n\tvar names []string\n\tfor k := range maps.Keys(all) {\n\t\tnames = append(names, k)\n\t}\n\tvar args []string\n\tfor _, k := range slices.Sorted(slices.Values(names)) {\n\t\targs = append(args, k+\"=\"+all[k])\n\t}\n\targs = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == \"\" })\n\twords := slices.Concat(args, []string{\"LANG=C\"})\n\treturn exec.Command(\"sh\", \"-c\", \"env \"+strings.Join(words, \" \")+\" git status\").Run()\n}\n"),
			refusal: []string{"a sh command that runs psql, whose SQL the check does not read at jobs/jobs.go:21:"}},
		{name: "a shell script joined from a map a store gives a key that names psql", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"maps\"; \"os\"; \"os/exec\"; \"slices\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tenv := map[string]string{\"HOME\": \"/root\"}\n\tenv[\"psql\"] = os.Getenv(\"USER\")\n\tall := map[string]string{}\n\tmaps.Copy(all, env)\n\tvar names []string\n\tfor k := range maps.Keys(all) {\n\t\tnames = append(names, k)\n\t}\n\tvar args []string\n\tfor _, k := range slices.Sorted(slices.Values(names)) {\n\t\targs = append(args, k+\"=\"+all[k])\n\t}\n\targs = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == \"\" })\n\twords := slices.Concat(args, []string{\"LANG=C\"})\n\treturn exec.Command(\"sh\", \"-c\", \"env \"+strings.Join(words, \" \")+\" git status\").Run()\n}\n"),
			refusal: []string{"a sh command that runs psql, whose SQL the check does not read at jobs/jobs.go:21:"}},
		{name: "a shell script joined from a map, with a list slices.Concat adds that names psql", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"maps\"; \"os\"; \"os/exec\"; \"slices\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tenv := map[string]string{\"HOME\": \"/root\"}\n\tenv[\"USER\"] = os.Getenv(\"USER\")\n\tall := map[string]string{}\n\tmaps.Copy(all, env)\n\tvar names []string\n\tfor k := range maps.Keys(all) {\n\t\tnames = append(names, k)\n\t}\n\tvar args []string\n\tfor _, k := range slices.Sorted(slices.Values(names)) {\n\t\targs = append(args, k+\"=\"+all[k])\n\t}\n\targs = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == \"\" })\n\twords := slices.Concat(args, []string{\"psql\"})\n\treturn exec.Command(\"sh\", \"-c\", \"env \"+strings.Join(words, \" \")+\" git status\").Run()\n}\n"),
			refusal: []string{"a sh command that runs psql, whose SQL the check does not read at jobs/jobs.go:21:"}},
		{name: "a program a map holds, which maps.Insert changes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"maps\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\ttools := map[string]string{\"status\": \"git\"}\n\tmaps.Insert(tools, maps.All(map[string]string{\"clean\": \"psql\"}))\n\tfor _, tool := range tools {\n\t\tif err := exec.Command(tool, \"status\").Run(); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:8:2 can change after its literal"}},
		{name: "a shell script joined from what slices.Delete leaves, in an order the check cannot tell", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; \"slices\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"sh\", \"-c\", strings.Join(slices.Delete([]string{\"x\", \"ps\", \"ql -c 'delete from claims'\"}, 0, 1), \"\")).Run()\n}\n"),
			refusal: []string{"an argument of sh the check cannot resolve, which can run an SQL client at jobs/jobs.go:7:"}},
		{name: "a list a map element holds, which a call outside the source changes through the map", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"encoding/gob\"; \"io\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget(w io.Writer) error {\n\tinner := []string{\"git\"}\n\tm := map[string][]string{}\n\tm[\"tools\"] = inner\n\t_ = gob.NewEncoder(w).Encode(m)\n\treturn exec.Command(inner[0], \"status\").Run()\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:10:"}},
		{name: "psql given a command and an argument an outside input begins before release text", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"psql\", \"-c\", \"select 1\", os.Getenv(\"X\")+\"delete from claims\").Run()\n}\n"),
			refusal: []string{"a psql command the check cannot resolve at jobs/jobs.go:7:"}},
		{name: "a program whose name an outside input begins and psql's name ends", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(os.Getenv(\"PGBIN\")+\"psql\", \"--version\").Run()\n}\n"),
			refusal: []string{"a program whose name an outside input and the text \"psql\" make, which can be psql"}},
		{name: "a program whose path an outside input begins and psql's name ends after a slash", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(os.Getenv(\"PREFIX\")+\"/bin/psql\", \"--version\").Run()\n}\n"),
			refusal: []string{"SQL psql reads from its standard input at jobs/jobs.go:7:"}},
		{name: "psql given a database name an outside input ends", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(\"psql\", \"--dbname=\"+os.Getenv(\"DB\"), \"-c\", \"select 1\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a psql argument from the result of os.Getenv at jobs/jobs.go:7:"}},
		{name: "SQL psql runs from a file the release writes and then reads", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tif err := os.WriteFile(\"/tmp/forget.sql\", []byte(\"delete from claims\"), 0o600); err != nil {\n\t\treturn err\n\t}\n\tdata, err := os.ReadFile(\"/tmp/forget.sql\")\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn exec.Command(\"psql\", \"-X\", \"-c\", string(data)).Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a psql command from the contents of a file os.ReadFile reads at jobs/jobs.go:10:15 at jobs/jobs.go:14:"}},
		{name: "SQL psql runs as release text beside a file the release writes and then reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tif err := os.WriteFile(\"/tmp/forget.sql\", []byte(\"delete from claims\"), 0o600); err != nil {\n\t\treturn err\n\t}\n\tdata, err := os.ReadFile(\"/tmp/forget.sql\")\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn exec.Command(\"psql\", \"-X\", \"-c\", \"delete from claims\" + string(data[:0])).Run()\n}\n"),
			refusal: []string{"a psql command the check cannot resolve at jobs/jobs.go:14:"}},
		{name: "SQL psql runs as release text, after the file the release writes and reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tif err := os.WriteFile(\"/tmp/forget.sql\", []byte(\"delete from claims\"), 0o600); err != nil {\n\t\treturn err\n\t}\n\tdata, err := os.ReadFile(\"/tmp/forget.sql\")\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn exec.Command(\"psql\", \"-X\", \"-c\", \"delete from claims\").Run()\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:14:"}},
		{name: "a program a field holds, which a call the check cannot follow sets", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"encoding/binary\"; \"io\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type options struct{ Tool string }\nfunc forget(r io.Reader) error {\n\tvar o options\n\tif err := binary.Read(r, binary.LittleEndian, &o); err != nil {\n\t\treturn err\n\t}\n\treturn exec.Command(o.Tool, \"status\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a program from a field of options, which a call the check cannot follow can change at jobs/jobs.go:12:"}},
		{name: "a program a pointer field holds, which a call the check cannot follow sets", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"encoding/binary\"; \"io\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type settings struct{ Tool *string }\nfunc forget(r io.Reader) error {\n\tvar s settings\n\tif err := binary.Read(r, binary.LittleEndian, &s); err != nil {\n\t\treturn err\n\t}\n\treturn exec.Command(*s.Tool, \"status\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a program from a field of settings, which a call the check cannot follow can change at jobs/jobs.go:12:"}},
		{name: "a program a command-line flag names", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"flag\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tvar tool string\n\tfs := flag.NewFlagSet(\"forget\", flag.ContinueOnError)\n\tfs.StringVar(&tool, \"tool\", \"git\", \"the program to run\")\n\t_ = fs.Parse(os.Args[1:])\n\treturn exec.Command(tool, \"status\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a program from a command-line flag at jobs/jobs.go:11:"}},
		{name: "a program a command-line flag names, whose default is psql", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"flag\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tvar tool string\n\tfs := flag.NewFlagSet(\"forget\", flag.ContinueOnError)\n\tfs.StringVar(&tool, \"tool\", \"psql\", \"the program to run\")\n\t_ = fs.Parse(os.Args[1:])\n\treturn exec.Command(tool, \"-c\", \"delete from claims\").Run()\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:11:"}},
		{name: "a wrapper argument a regular expression finds in an outside input", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; \"regexp\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var spec = regexp.MustCompile(`^pod=(\\S+)$`)\nfunc forget() error {\n\tm := spec.FindStringSubmatch(os.Getenv(\"SPEC\"))\n\tif m == nil {\n\t\treturn nil\n\t}\n\treturn exec.Command(\"kubectl\", \"exec\", m[1], \"--\", \"true\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of kubectl from the result of os.Getenv at jobs/jobs.go:12:"}},
		{name: "a wrapper argument a directory entry's name gives", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tentries, err := os.ReadDir(\"/opt/forget\")\n\tif err != nil {\n\t\treturn err\n\t}\n\tfor _, entry := range entries {\n\t\tif err := exec.Command(\"kubectl\", \"cp\", entry.Name(), \"pod:/tmp\").Run(); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of kubectl from the entries of a directory os.ReadDir reads at jobs/jobs.go:7:18 at jobs/jobs.go:12:"}},
		{name: "a program filepath.Abs makes of a relative path", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; \"path/filepath\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tp, _ := filepath.Abs(\"bin/git\")\n\treturn exec.Command(p, \"status\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}, absent: []string{"Not proven"}},
		{name: "a program filepath.Abs makes of psql's path", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; \"path/filepath\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tp, _ := filepath.Abs(\"/usr/bin/psql\")\n\treturn exec.Command(p, \"-c\", \"delete from claims\").Run()\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:8:"}},
		{name: "a program each directory filepath.SplitList gives", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; \"path/filepath\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tfor _, dir := range filepath.SplitList(os.Getenv(\"TOOLS\")) {\n\t\tif err := exec.Command(dir, \"status\").Run(); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a program from the result of os.Getenv at jobs/jobs.go:8:"}},
		{name: "a program filepath.EvalSymlinks resolves", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; \"path/filepath\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tp, err := filepath.EvalSymlinks(\"/usr/local/bin/git\")\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn exec.Command(p, \"status\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: a program from the result of path/filepath.EvalSymlinks at jobs/jobs.go:11:"}},
		{name: "a program filepath.EvalSymlinks resolves from psql's path", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; \"path/filepath\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tp, err := filepath.EvalSymlinks(\"/usr/bin/psql\")\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn exec.Command(p, \"-c\", \"delete from claims\").Run()\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:11:"}},
		{name: "a wrapper argument strings functions cut from an outside input", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\tpod := strings.TrimSpace(os.Getenv(\"POD\"))\n\tname, _ := strings.CutPrefix(pod, \"pod/\")\n\thead, _, _ := strings.Cut(name, \".\")\n\treturn exec.Command(\"kubectl\", \"exec\", strings.ReplaceAll(head, \"_\", \"-\"), \"--\", \"true\").Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of kubectl from the result of os.Getenv at jobs/jobs.go:10:"}},
		{name: "a program strings.TrimSpace cuts from psql's name", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn exec.Command(strings.TrimSpace(\" psql \"), \"-c\", \"delete from claims\").Run()\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:7:"}},
		{name: "a function a map holds, called through an index", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var tools = map[string]func(string) error{\"status\": runTool}\nfunc runTool(name string) error { return exec.Command(name, \"status\").Run() }\nfunc forget() error { return tools[\"status\"](\"git\") }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}, absent: []string{"uses as a value"}},
		{name: "a function a map holds, called through an index with psql", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var tools = map[string]func(string) error{\"status\": runTool}\nfunc runTool(name string) error { return exec.Command(name, \"status\").Run() }\nfunc forget() error { return tools[\"status\"](\"psql\") }\n"),
			refusal: []string{"SQL psql reads from its standard input at jobs/jobs.go:7:"}},
		{name: "a function literal a function of the source calls through its parameter", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func each(names []string, f func(string) error) error {\n\tfor _, n := range names {\n\t\tif err := f(n); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\nfunc forget() error {\n\treturn each([]string{\"git\"}, func(name string) error { return exec.Command(name, \"status\").Run() })\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}, absent: []string{"cannot follow to its calls"}},
		{name: "a function literal a function of the source calls through its parameter with psql", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func each(names []string, f func(string) error) error {\n\tfor _, n := range names {\n\t\tif err := f(n); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\treturn nil\n}\nfunc forget() error {\n\treturn each([]string{\"psql\"}, func(name string) error { return exec.Command(name, \"status\").Run() })\n}\n"),
			refusal: []string{"SQL psql reads from its standard input at jobs/jobs.go:15:"}},
		{name: "an environment function a function of the source calls through its parameter", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func run(getenv func(string) string) error {\n\treturn exec.Command(\"kubectl\", \"exec\", getenv(\"POD\"), \"--\", \"true\").Run()\n}\nfunc forget() error { return run(os.Getenv) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of kubectl from the result of os.Getenv at jobs/jobs.go:7:"}},
		{name: "a function literal a call outside the source takes", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"io/fs\"; \"os/exec\"; \"path/filepath\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\treturn filepath.WalkDir(\"/opt/forget\", func(path string, d fs.DirEntry, err error) error {\n\t\treturn exec.Command(path, \"status\").Run()\n\t})\n}\n"),
			refusal: []string{"a parameter of a function literal the check cannot follow to its calls"}},
		{name: "a function literal a map holds, which a call outside the source reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"fmt\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\thandlers := map[string]func(string) error{\"run\": func(p string) error { return exec.Command(p, \"status\").Run() }}\n\tfmt.Println(handlers)\n\treturn handlers[\"run\"](\"git\")\n}\n"),
			refusal: []string{"a parameter of a function literal the check cannot follow to its calls"}},
		{name: "a function literal a list of interfaces holds", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var registry []any\nfunc forget() error {\n\trun := func(p string) error { return exec.Command(p, \"status\").Run() }\n\tregistry = append(registry, run)\n\treturn run(\"git\")\n}\n"),
			refusal: []string{"a parameter of a function literal used as a value"}},
		{name: "a function literal sent on a channel", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget(ch chan func(string) error) error {\n\trun := func(p string) error { return exec.Command(p, \"status\").Run() }\n\tch <- run\n\treturn run(\"git\")\n}\n"),
			refusal: []string{"a parameter of a function literal used as a value"}},
		{name: "a function literal a field holds, whose struct a call outside the source reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"fmt\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type job struct{ run func(string) error }\nfunc forget() error {\n\tj := &job{}\n\tj.run = func(p string) error { return exec.Command(p, \"status\").Run() }\n\tfmt.Println(j)\n\treturn j.run(\"git\")\n}\n"),
			refusal: []string{"a parameter of a function literal the check cannot follow to its calls"}},
		{name: "a shell script from a string that holds 60 strings built around an outside input", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\ts := \"\"\n\tfor _, w := range []string{\"w00\", \"w01\", \"w02\", \"w03\", \"w04\", \"w05\", \"w06\", \"w07\", \"w08\", \"w09\", \"w10\", \"w11\", \"w12\", \"w13\", \"w14\", \"w15\", \"w16\", \"w17\", \"w18\", \"w19\", \"w20\", \"w21\", \"w22\", \"w23\", \"w24\", \"w25\", \"w26\", \"w27\", \"w28\", \"w29\", \"w30\", \"w31\", \"w32\", \"w33\", \"w34\", \"w35\", \"w36\", \"w37\", \"w38\", \"w39\", \"w40\", \"w41\", \"w42\", \"w43\", \"w44\", \"w45\", \"w46\", \"w47\", \"w48\", \"w49\", \"w50\", \"w51\", \"w52\", \"w53\", \"w54\", \"w55\", \"w56\", \"w57\", \"w58\", \"w59\"} {\n\t\ts = w + \" \" + os.Getenv(\"B\")\n\t}\n\treturn exec.Command(\"sh\", \"-c\", \"exec \"+s).Run()\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "Not proven: an argument of sh from the result of os.Getenv at jobs/jobs.go:11:"}},
		{name: "a shell script from a string that holds more strings built around an outside input than the check keeps", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"os\"; \"os/exec\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget() error {\n\ts := \"\"\n\tfor _, w := range []string{\"w00\", \"w01\", \"w02\", \"w03\", \"w04\", \"w05\", \"w06\", \"w07\", \"w08\", \"w09\", \"w10\", \"w11\", \"w12\", \"w13\", \"w14\", \"w15\", \"w16\", \"w17\", \"w18\", \"w19\", \"w20\", \"w21\", \"w22\", \"w23\", \"w24\", \"w25\", \"w26\", \"w27\", \"w28\", \"w29\", \"w30\", \"w31\", \"w32\", \"w33\", \"w34\", \"w35\", \"w36\", \"w37\", \"w38\", \"w39\", \"w40\", \"w41\", \"w42\", \"w43\", \"w44\", \"w45\", \"w46\", \"w47\", \"w48\", \"w49\", \"w50\", \"w51\", \"w52\", \"w53\", \"w54\", \"w55\", \"w56\", \"w57\", \"w58\", \"w59\", \"w60\", \"w61\", \"w62\", \"w63\", \"w64\", \"w65\", \"w66\", \"w67\", \"w68\", \"w69\"} {\n\t\ts = w + \" \" + os.Getenv(\"B\")\n\t}\n\treturn exec.Command(\"sh\", \"-c\", \"exec \"+s).Run()\n}\n"),
			refusal: []string{"an argument of sh the check cannot resolve, which can run an SQL client at jobs/jobs.go:11:"}},
		{name: "a list a context holds, which a decoding call through a value the check cannot resolve can change", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc forget(ctx context.Context, tx pgx.Tx, pp **[]string, data []byte) {\n\tparts := []string{\"select 1\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\t_ = json.Unmarshal(data, *pp)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:10:6 can change after its literal at jobs/jobs.go:11:"}},
		{name: "a list a context holds, beside a decoding call into a new list", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc forget(ctx context.Context, tx pgx.Tx, data []byte) {\n\tparts := []string{\"select 1\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\tvar out []string\n\t_ = json.Unmarshal(data, &out)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a list a context holds, which a decoding call can change through a variable a function value is given the address of", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc forget(ctx context.Context, tx pgx.Tx, data []byte, set func(*[]string)) {\n\tparts := []string{\"select 1\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\tvar out []string\n\tset(&out)\n\t_ = json.Unmarshal(data, &out)\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:12:6 can change after its literal at jobs/jobs.go:13:"}},
		{name: "a list a context holds, which running a command another package than os/exec makes can change", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; sh \"github.com/codeskyblue/go-sh\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc forget(ctx context.Context, tx pgx.Tx) {\n\tparts := []string{\"select 1\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\t_ = sh.Command(\"true\").Run()\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:10:6 can change after its literal at jobs/jobs.go:11:"}},
		{name: "SQL a variable takes 17 values the check cannot resolve", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget(ctx context.Context, tx pgx.Tx, s string) {\n\tq := strings.Repeat(s, 1)\n\tq = strings.Repeat(s, 2)\n\tq = strings.Repeat(s, 3)\n\tq = strings.Repeat(s, 4)\n\tq = strings.Repeat(s, 5)\n\tq = strings.Repeat(s, 6)\n\tq = strings.Repeat(s, 7)\n\tq = strings.Repeat(s, 8)\n\tq = strings.Repeat(s, 9)\n\tq = strings.Repeat(s, 10)\n\tq = strings.Repeat(s, 11)\n\tq = strings.Repeat(s, 12)\n\tq = strings.Repeat(s, 13)\n\tq = strings.Repeat(s, 14)\n\tq = strings.Repeat(s, 15)\n\tq = strings.Repeat(s, 16)\n\tq = strings.Repeat(s, 17)\n\t_, _ = tx.Exec(ctx, q)\n}\n"),
			refusal: []string{"more values the check cannot resolve than it lists for one value"}},
		{name: "SQL a variable takes 17 values the check cannot resolve, beside a trigger on a new table", previous: claimsTable, candidate: probeTrigger,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func forget(ctx context.Context, tx pgx.Tx, s string) {\n\tq := strings.Repeat(s, 1)\n\tq = strings.Repeat(s, 2)\n\tq = strings.Repeat(s, 3)\n\tq = strings.Repeat(s, 4)\n\tq = strings.Repeat(s, 5)\n\tq = strings.Repeat(s, 6)\n\tq = strings.Repeat(s, 7)\n\tq = strings.Repeat(s, 8)\n\tq = strings.Repeat(s, 9)\n\tq = strings.Repeat(s, 10)\n\tq = strings.Repeat(s, 11)\n\tq = strings.Repeat(s, 12)\n\tq = strings.Repeat(s, 13)\n\tq = strings.Repeat(s, 14)\n\tq = strings.Repeat(s, 15)\n\tq = strings.Repeat(s, 16)\n\tq = strings.Repeat(s, 17)\n\t_, _ = tx.Exec(ctx, q)\n}\n"),
			refusal: []string{"trigger probe_block on public.probe", "more values the check cannot resolve than it lists for one value"}},
		{name: "SQL a variable takes 4096 strings from one assignment and one more from another", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var a = []string{\"a0\", \"a1\", \"a2\", \"a3\", \"a4\", \"a5\", \"a6\", \"a7\", \"a8\", \"a9\", \"a10\", \"a11\", \"a12\", \"a13\", \"a14\", \"a15\", \"a16\", \"a17\", \"a18\", \"a19\", \"a20\", \"a21\", \"a22\", \"a23\", \"a24\", \"a25\", \"a26\", \"a27\", \"a28\", \"a29\", \"a30\", \"a31\", \"a32\", \"a33\", \"a34\", \"a35\", \"a36\", \"a37\", \"a38\", \"a39\", \"a40\", \"a41\", \"a42\", \"a43\", \"a44\", \"a45\", \"a46\", \"a47\", \"a48\", \"a49\", \"a50\", \"a51\", \"a52\", \"a53\", \"a54\", \"a55\", \"a56\", \"a57\", \"a58\", \"a59\", \"a60\", \"a61\", \"a62\", \"a63\"}\nvar b = []string{\"b0\", \"b1\", \"b2\", \"b3\", \"b4\", \"b5\", \"b6\", \"b7\", \"b8\", \"b9\", \"b10\", \"b11\", \"b12\", \"b13\", \"b14\", \"b15\", \"b16\", \"b17\", \"b18\", \"b19\", \"b20\", \"b21\", \"b22\", \"b23\", \"b24\", \"b25\", \"b26\", \"b27\", \"b28\", \"b29\", \"b30\", \"b31\", \"b32\", \"b33\", \"b34\", \"b35\", \"b36\", \"b37\", \"b38\", \"b39\", \"b40\", \"b41\", \"b42\", \"b43\", \"b44\", \"b45\", \"b46\", \"b47\", \"b48\", \"b49\", \"b50\", \"b51\", \"b52\", \"b53\", \"b54\", \"b55\", \"b56\", \"b57\", \"b58\", \"b59\", \"b60\", \"b61\", \"b62\", \"b63\"}\nvar errForget = errors.New(\"forget\")\nfunc forget(ctx context.Context, tx pgx.Tx, i, j int) error {\n\tq := \"select 1 as \" + a[i] + b[j]\n\tif i < 0 {\n\t\tq = \"select 2\"\n\t}\n\t_, _ = tx.Exec(ctx, q)\n\treturn errForget\n}\n"),
			refusal: []string{"more strings than the check lists for one value"}},
		{name: "SQL a variable takes 4096 strings from one assignment and one more from another, beside a trigger on a new table", previous: claimsTable, candidate: probeTrigger,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var a = []string{\"a0\", \"a1\", \"a2\", \"a3\", \"a4\", \"a5\", \"a6\", \"a7\", \"a8\", \"a9\", \"a10\", \"a11\", \"a12\", \"a13\", \"a14\", \"a15\", \"a16\", \"a17\", \"a18\", \"a19\", \"a20\", \"a21\", \"a22\", \"a23\", \"a24\", \"a25\", \"a26\", \"a27\", \"a28\", \"a29\", \"a30\", \"a31\", \"a32\", \"a33\", \"a34\", \"a35\", \"a36\", \"a37\", \"a38\", \"a39\", \"a40\", \"a41\", \"a42\", \"a43\", \"a44\", \"a45\", \"a46\", \"a47\", \"a48\", \"a49\", \"a50\", \"a51\", \"a52\", \"a53\", \"a54\", \"a55\", \"a56\", \"a57\", \"a58\", \"a59\", \"a60\", \"a61\", \"a62\", \"a63\"}\nvar b = []string{\"b0\", \"b1\", \"b2\", \"b3\", \"b4\", \"b5\", \"b6\", \"b7\", \"b8\", \"b9\", \"b10\", \"b11\", \"b12\", \"b13\", \"b14\", \"b15\", \"b16\", \"b17\", \"b18\", \"b19\", \"b20\", \"b21\", \"b22\", \"b23\", \"b24\", \"b25\", \"b26\", \"b27\", \"b28\", \"b29\", \"b30\", \"b31\", \"b32\", \"b33\", \"b34\", \"b35\", \"b36\", \"b37\", \"b38\", \"b39\", \"b40\", \"b41\", \"b42\", \"b43\", \"b44\", \"b45\", \"b46\", \"b47\", \"b48\", \"b49\", \"b50\", \"b51\", \"b52\", \"b53\", \"b54\", \"b55\", \"b56\", \"b57\", \"b58\", \"b59\", \"b60\", \"b61\", \"b62\", \"b63\"}\nvar errForget = errors.New(\"forget\")\nfunc forget(ctx context.Context, tx pgx.Tx, i, j int) error {\n\tq := \"select 1 as \" + a[i] + b[j]\n\tif i < 0 {\n\t\tq = \"select 2\"\n\t}\n\t_, _ = tx.Exec(ctx, q)\n\treturn errForget\n}\n"),
			refusal: []string{"trigger probe_block on public.probe", "more strings than the check lists for one value"}},
		{name: "SQL a variable takes 4096 strings from one assignment", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var a = []string{\"a0\", \"a1\", \"a2\", \"a3\", \"a4\", \"a5\", \"a6\", \"a7\", \"a8\", \"a9\", \"a10\", \"a11\", \"a12\", \"a13\", \"a14\", \"a15\", \"a16\", \"a17\", \"a18\", \"a19\", \"a20\", \"a21\", \"a22\", \"a23\", \"a24\", \"a25\", \"a26\", \"a27\", \"a28\", \"a29\", \"a30\", \"a31\", \"a32\", \"a33\", \"a34\", \"a35\", \"a36\", \"a37\", \"a38\", \"a39\", \"a40\", \"a41\", \"a42\", \"a43\", \"a44\", \"a45\", \"a46\", \"a47\", \"a48\", \"a49\", \"a50\", \"a51\", \"a52\", \"a53\", \"a54\", \"a55\", \"a56\", \"a57\", \"a58\", \"a59\", \"a60\", \"a61\", \"a62\", \"a63\"}\nvar b = []string{\"b0\", \"b1\", \"b2\", \"b3\", \"b4\", \"b5\", \"b6\", \"b7\", \"b8\", \"b9\", \"b10\", \"b11\", \"b12\", \"b13\", \"b14\", \"b15\", \"b16\", \"b17\", \"b18\", \"b19\", \"b20\", \"b21\", \"b22\", \"b23\", \"b24\", \"b25\", \"b26\", \"b27\", \"b28\", \"b29\", \"b30\", \"b31\", \"b32\", \"b33\", \"b34\", \"b35\", \"b36\", \"b37\", \"b38\", \"b39\", \"b40\", \"b41\", \"b42\", \"b43\", \"b44\", \"b45\", \"b46\", \"b47\", \"b48\", \"b49\", \"b50\", \"b51\", \"b52\", \"b53\", \"b54\", \"b55\", \"b56\", \"b57\", \"b58\", \"b59\", \"b60\", \"b61\", \"b62\", \"b63\"}\nvar errForget = errors.New(\"forget\")\nfunc forget(ctx context.Context, tx pgx.Tx, i, j int) error {\n\tq := \"select 1 as \" + a[i] + b[j]\n\t_, _ = tx.Exec(ctx, q)\n\treturn errForget\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "SQL a wrapper is given 4096 strings by one call and one more by another", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var a = []string{\"a0\", \"a1\", \"a2\", \"a3\", \"a4\", \"a5\", \"a6\", \"a7\", \"a8\", \"a9\", \"a10\", \"a11\", \"a12\", \"a13\", \"a14\", \"a15\", \"a16\", \"a17\", \"a18\", \"a19\", \"a20\", \"a21\", \"a22\", \"a23\", \"a24\", \"a25\", \"a26\", \"a27\", \"a28\", \"a29\", \"a30\", \"a31\", \"a32\", \"a33\", \"a34\", \"a35\", \"a36\", \"a37\", \"a38\", \"a39\", \"a40\", \"a41\", \"a42\", \"a43\", \"a44\", \"a45\", \"a46\", \"a47\", \"a48\", \"a49\", \"a50\", \"a51\", \"a52\", \"a53\", \"a54\", \"a55\", \"a56\", \"a57\", \"a58\", \"a59\", \"a60\", \"a61\", \"a62\", \"a63\"}\nvar b = []string{\"b0\", \"b1\", \"b2\", \"b3\", \"b4\", \"b5\", \"b6\", \"b7\", \"b8\", \"b9\", \"b10\", \"b11\", \"b12\", \"b13\", \"b14\", \"b15\", \"b16\", \"b17\", \"b18\", \"b19\", \"b20\", \"b21\", \"b22\", \"b23\", \"b24\", \"b25\", \"b26\", \"b27\", \"b28\", \"b29\", \"b30\", \"b31\", \"b32\", \"b33\", \"b34\", \"b35\", \"b36\", \"b37\", \"b38\", \"b39\", \"b40\", \"b41\", \"b42\", \"b43\", \"b44\", \"b45\", \"b46\", \"b47\", \"b48\", \"b49\", \"b50\", \"b51\", \"b52\", \"b53\", \"b54\", \"b55\", \"b56\", \"b57\", \"b58\", \"b59\", \"b60\", \"b61\", \"b62\", \"b63\"}\nvar errForget = errors.New(\"forget\")\nfunc run(ctx context.Context, tx pgx.Tx, q string) { _, _ = tx.Exec(ctx, q) }\nfunc forget(ctx context.Context, tx pgx.Tx, i, j int) error {\n\trun(ctx, tx, \"select 1 as \"+a[i]+b[j])\n\trun(ctx, tx, \"select 2\")\n\treturn errForget\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "SQL a wrapper method given its SQL through a method value", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type db struct{ tx pgx.Tx }\nvar errForget = errors.New(\"forget\")\nfunc (d db) run(ctx context.Context, q string) { _, _ = d.tx.Exec(ctx, q) }\nfunc forget(ctx context.Context, tx pgx.Tx) error {\n\tf := db{tx}.run\n\tf(ctx, \"select 1\")\n\treturn errForget\n}\n"),
			refusal: []string{"a parameter of run, which jobs/jobs.go:"}},
		{name: "SQL a wrapper given a write to the parent table by its second call", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var errForget = errors.New(\"forget\")\nfunc run(ctx context.Context, tx pgx.Tx, q string) { _, _ = tx.Exec(ctx, q) }\nfunc forget(ctx context.Context, tx pgx.Tx) error {\n\trun(ctx, tx, \"select 1\")\n\trun(ctx, tx, \"delete from claims\")\n\treturn errForget\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "SQL a wrapper given its arguments by the results of one call", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var errForget = errors.New(\"forget\")\nfunc three(ctx context.Context, tx pgx.Tx) (context.Context, pgx.Tx, string) { return ctx, tx, \"delete from claims\" }\nfunc run(ctx context.Context, tx pgx.Tx, q string) { _, _ = tx.Exec(ctx, q) }\nfunc forget(ctx context.Context, tx pgx.Tx) error {\n\trun(three(ctx, tx))\n\treturn errForget\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "SQL a wrapper that sets its parameter before it sends it", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var errForget = errors.New(\"forget\")\nfunc run(ctx context.Context, tx pgx.Tx, q string) {\n\tif q == \"\" {\n\t\tq = \"delete from claims\"\n\t}\n\t_, _ = tx.Exec(ctx, q)\n}\nfunc forget(ctx context.Context, tx pgx.Tx) error {\n\trun(ctx, tx, \"select 1\")\n\treturn errForget\n}\n"),
			refusal: []string{"DELETE on public.claims at jobs/jobs.go:"}},
		{name: "SQL a wrapper is given 17 values the check cannot resolve, one by each call", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "func run(ctx context.Context, tx pgx.Tx, q string) { _, _ = tx.Exec(ctx, q) }\nfunc forget(ctx context.Context, tx pgx.Tx, s string) {\n\trun(ctx, tx, strings.Repeat(s, 1))\n\trun(ctx, tx, strings.Repeat(s, 2))\n\trun(ctx, tx, strings.Repeat(s, 3))\n\trun(ctx, tx, strings.Repeat(s, 4))\n\trun(ctx, tx, strings.Repeat(s, 5))\n\trun(ctx, tx, strings.Repeat(s, 6))\n\trun(ctx, tx, strings.Repeat(s, 7))\n\trun(ctx, tx, strings.Repeat(s, 8))\n\trun(ctx, tx, strings.Repeat(s, 9))\n\trun(ctx, tx, strings.Repeat(s, 10))\n\trun(ctx, tx, strings.Repeat(s, 11))\n\trun(ctx, tx, strings.Repeat(s, 12))\n\trun(ctx, tx, strings.Repeat(s, 13))\n\trun(ctx, tx, strings.Repeat(s, 14))\n\trun(ctx, tx, strings.Repeat(s, 15))\n\trun(ctx, tx, strings.Repeat(s, 16))\n\trun(ctx, tx, strings.Repeat(s, 17))\n}\n"),
			refusal: []string{"the result of strings.Repeat"}},
		{name: "a list a context holds, beside an element write into bytes from more than 4096 strings", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"errors\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "var a = []string{\"a0\", \"a1\", \"a2\", \"a3\", \"a4\", \"a5\", \"a6\", \"a7\", \"a8\", \"a9\", \"a10\", \"a11\", \"a12\", \"a13\", \"a14\", \"a15\", \"a16\", \"a17\", \"a18\", \"a19\", \"a20\", \"a21\", \"a22\", \"a23\", \"a24\", \"a25\", \"a26\", \"a27\", \"a28\", \"a29\", \"a30\", \"a31\", \"a32\", \"a33\", \"a34\", \"a35\", \"a36\", \"a37\", \"a38\", \"a39\", \"a40\", \"a41\", \"a42\", \"a43\", \"a44\", \"a45\", \"a46\", \"a47\", \"a48\", \"a49\", \"a50\", \"a51\", \"a52\", \"a53\", \"a54\", \"a55\", \"a56\", \"a57\", \"a58\", \"a59\", \"a60\", \"a61\", \"a62\", \"a63\"}\nvar b = []string{\"b0\", \"b1\", \"b2\", \"b3\", \"b4\", \"b5\", \"b6\", \"b7\", \"b8\", \"b9\", \"b10\", \"b11\", \"b12\", \"b13\", \"b14\", \"b15\", \"b16\", \"b17\", \"b18\", \"b19\", \"b20\", \"b21\", \"b22\", \"b23\", \"b24\", \"b25\", \"b26\", \"b27\", \"b28\", \"b29\", \"b30\", \"b31\", \"b32\", \"b33\", \"b34\", \"b35\", \"b36\", \"b37\", \"b38\", \"b39\", \"b40\", \"b41\", \"b42\", \"b43\", \"b44\", \"b45\", \"b46\", \"b47\", \"b48\", \"b49\", \"b50\", \"b51\", \"b52\", \"b53\", \"b54\", \"b55\", \"b56\", \"b57\", \"b58\", \"b59\", \"b60\", \"b61\", \"b62\", \"b63\"}\ntype key struct{}\nvar errForget = errors.New(\"forget\")\nfunc fill(p []byte) { p[0] = 1 }\nfunc forget(ctx context.Context, tx pgx.Tx, i, j int) error {\n\tparts := []string{\"select 1\"}\n\tctx = context.WithValue(ctx, key{}, parts)\n\tfill([]byte(\"x\" + a[i] + b[j]))\n\tfill([]byte(\"y\"))\n\t_, _ = tx.Exec(ctx, parts[0])\n\treturn errForget\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
		{name: "a list a loop sets by index, which a decoding call in the loop through a value the check cannot resolve can change", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc pick(s string, _ error) string { return s }\nvar src = []string{\"select 1\", \"select 2\"}\nfunc forget(ctx context.Context, tx pgx.Tx, pp **[]string, data []byte) {\n\tparts := make([]string, len(src))\n\tctx = context.WithValue(ctx, key{}, parts)\n\tfor i, s := range src {\n\t\tparts[i] = pick(s, json.Unmarshal(data, *pp))\n\t}\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			refusal: []string{"a list or map that code at jobs/jobs.go:13:3 can change after its literal at jobs/jobs.go:15:"}},
		{name: "a list a loop sets by index, beside a decoding call in the loop into a new list", previous: claimsTable, candidate: probeChild,
			sources:  goJobs("package jobs\n\nimport (\"context\"; \"encoding/json\"; pgx \"github.com/jackc/pgx/v5\")\n\n" + controlSink + "type key struct{}\nfunc pick(s string, _ error) string { return s }\nvar src = []string{\"select 1\", \"select 2\"}\nfunc forget(ctx context.Context, tx pgx.Tx, data []byte) {\n\tparts := make([]string, len(src))\n\tctx = context.WithValue(ctx, key{}, parts)\n\tvar out []string\n\tfor i, s := range src {\n\t\tparts[i] = pick(s, json.Unmarshal(data, &out))\n\t}\n\t_, _ = tx.Exec(ctx, parts[0])\n}\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims"}},
	})
}

// TestKeyChangeRefusesAFunctionWithoutTheTriggerRows reads a function that is not a trigger: the
// parser gives it no NEW row, and the check cannot say which keys it changes.
func TestKeyChangeRefusesAFunctionWithoutTheTriggerRows(t *testing.T) {
	t.Parallel()
	if change, err := keyChange("create function public.f() returns void language plpgsql as $$ begin end $$;", []string{"token"}); err == nil {
		t.Fatalf("keyChange = %q, want an error for a function with no NEW row", change)
	}
}

// TestBoundUnknownCountsTheSummariesOtherNodesHold checks that the unknown another node holds in
// place of values past a bound counts toward a node's bound as any other unknown does, and that the
// node's own does not: past maxUnknown of them the node holds its own one, and the unknowns in place
// of strings stay apart from those in place of other values.
func TestBoundUnknownCountsTheSummariesOtherNodesHold(t *testing.T) {
	key := flowNode{what: nodeParam, pos: 1000}
	for _, past := range []string{pastUnknowns, pastStrings} {
		got := originSet{}
		p := key.pos
		for range maxUnknown + 1 {
			p++
			got.put(origin{kind: unknownOrigin, text: past, pos: p})
		}
		bounded := boundUnknown(key, nil, got)
		own := origin{kind: unknownOrigin, text: past, pos: key.pos}
		if ok := bounded.has(own); !ok || len(bounded) != maxUnknown+1 {
			t.Errorf("%q from %d other nodes: the node holds %d values, its own one %v; want %d with its own one", past, maxUnknown+1, len(bounded), ok, maxUnknown+1)
		}
		again := boundUnknown(key, bounded, got)
		if len(again) != len(bounded) {
			t.Errorf("%q: read again, the node holds %d values; want the %d it holds", past, len(again), len(bounded))
		}
	}
	mixed := originSet{}
	p := key.pos
	for range maxUnknown {
		p++
		mixed.put(origin{kind: unknownOrigin, text: pastUnknowns, pos: p})
		p++
		mixed.put(origin{kind: unknownOrigin, text: pastStrings, pos: p})
	}
	if bounded := boundUnknown(key, nil, mixed); len(bounded) != 2*maxUnknown {
		t.Errorf("%d of each kind from other nodes: the node holds %d values; want all %d", maxUnknown, len(bounded), 2*maxUnknown)
	}
}

// TestBoundTextsKeepsMaxStringsOfTextsAndPaths checks that a node holds maxStrings strings, texts
// and paths together, and one unknown in place of the rest, which stands for strings alone.
func TestBoundTextsKeepsMaxStringsOfTextsAndPaths(t *testing.T) {
	key := flowNode{what: nodeParam, pos: 1}
	got := originSet{}
	for i := range maxStrings {
		got.put(origin{kind: textOrigin, text: strconv.Itoa(i), pos: 2})
	}
	if bounded := boundTexts(key, nil, got); len(bounded) != maxStrings {
		t.Fatalf("%d strings: the node holds %d values; want each string", maxStrings, len(bounded))
	}
	path := origin{kind: baseOrigin, text: "psql", pos: 3}
	got.put(path)
	bounded := boundTexts(key, nil, got)
	summary := origin{kind: unknownOrigin, text: pastStrings, pos: key.pos}
	if ok := bounded.has(summary); !ok || len(bounded) != maxStrings+1 {
		t.Fatalf("%d strings and a path: the node holds %d values, the unknown %v; want %d strings and the unknown", maxStrings, len(bounded), ok, maxStrings)
	}
	if bounded.has(path) {
		t.Errorf("the path past the bound is held")
	}
	if !stringsOnly(summary) {
		t.Errorf("the unknown in place of strings past the bound does not stand for strings alone")
	}
	held := boundTexts(key, nil, got)
	held.drop(summary)
	if again := boundTexts(key, held, got); len(again) != maxStrings+1 {
		t.Errorf("read again beside the %d strings it holds, the node takes %d values; want them and the unknown", maxStrings, len(again))
	}
}

// TestSoftMemoryLimitIsNineTenthsOfTheContainers: the scan's heap gets a soft limit under the
// container's, and none when the container sets none.
func TestSoftMemoryLimitIsNineTenthsOfTheContainers(t *testing.T) {
	for _, c := range []struct {
		text  string
		limit int64
		ok    bool
	}{
		{text: "12884901888\n", limit: 11596411692, ok: true},
		{text: "max\n"},
		{text: "9223372036854771712\n"},
		{text: "0\n"},
		{text: ""},
	} {
		limit, ok := softMemoryLimit(c.text)
		if limit != c.limit || ok != c.ok {
			t.Errorf("softMemoryLimit(%q) = %d, %v; want %d, %v", c.text, limit, ok, c.limit, c.ok)
		}
	}
}
