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
			result, err := classifyMigration(tc.sql)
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
	if _, err := classifyMigration(sql); err == nil || !strings.Contains(err.Error(), "syntax error") || !strings.Contains(err.Error(), sql) {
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
		{"unique constraint", "alter table claims add constraint single_agent unique (session_agent);", "adds a UNIQUE constraint to public.claims"},
		{"unique index", "create unique index single_agent on claims (session_agent);", "adds a UNIQUE index to public.claims"},
		{"partial expression index rejects pause resume", "create index rollback_probe on project_pauses ((split_part(reason, ':', 2)::integer)) where ended_at is not null and reason like 'Incident:%';", "index rollback_probe on public.project_pauses has a WHERE predicate"},
		{"expression index", "create index rollback_probe on project_pauses ((split_part(reason, ':', 2)::integer));", "index rollback_probe on public.project_pauses has an expression key"},
		{"partial index with executable predicate", "create index rollback_probe on project_pauses (id) where case when ended_at is not null then split_part(reason, ':', 2)::integer > 0 else false end;", "index rollback_probe on public.project_pauses has a WHERE predicate"},
		{"whole row index expression", "create index rollback_probe on project_pauses ((project_pauses));", "index rollback_probe on public.project_pauses has an expression key"},
		{"inline check", "alter table claims add column counter integer default 0 check (counter > 0);", "adds a CHECK constraint to public.claims"},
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
		{"add-only migration", "alter table outbox add column refusals integer not null default 0; alter table answer_questions add column forward_refusals integer not null default 0;", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classifyMigration(tc.sql)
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
			result, err := classifyMigration(tc.sql)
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
			result, err := classifyMigration(tc.sql)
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
	clone := `{"Package":"` + store + `","Test":"TestOldWrite","Action":"output","Output":"template.go:99: rollback replay used a candidate-migrated clone"}` + "\n"
	writeFailure := `{"Package":"` + store + `","Test":"TestOldWrite","Action":"fail"}` + "\n"
	packages := `{"Package":"` + store + `","Action":"pass"}` + "\n" + `{"Package":"` + record + `","Action":"fail"}` + "\n"
	oldFailure := func(message string) string {
		return `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"record_test.go:7: ` + message + `"}` + "\n" +
			`{"Package":"` + record + `","Test":"TestExistingFailure","Action":"fail"}` + "\n"
	}
	recordPass := `{"Package":"` + record + `","Test":"TestOldRead","Action":"pass"}` + "\n"
	recordClone := `{"Package":"` + record + `","Test":"TestOldRead","Action":"output","Output":"template.go:99: rollback replay used a candidate-migrated clone"}` + "\n"
	base := pass + recordPass + oldFailure("missing relation at 127.0.0.1:20413 in 14.1ms") + packages
	failure := oldFailure("missing relation at 127.0.0.1:40961 in 43.7ms")
	progress := `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"rollback replay applied candidate migrations: 1"}` + "\n"
	accepted := `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"rollback replay accepted trigger rollback_probe on public.rollback_probes: the previous release's schema has no public.rollback_probes"}` + "\n"
	processLog := func(clock string) string {
		return `{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"` + clock + ` INFO outbox notice queued row=2 kind=goal-check issue=LEGION-801\n"}` + "\n" +
			`{"Package":"` + record + `","Test":"TestExistingFailure","Action":"output","Output":"` + clock + ` ERROR outbox notice queued outside a commit scope: its line was written at once callers=\"[noticelog.go:36]\"\n"}` + "\n"
	}
	good := clone + pass + recordClone + recordPass + progress + failure + packages
	traceSummary := func(count string) string {
		return `{"Package":"` + record + `","Action":"output","Output":"sqlcheck: ` + count +
			` statements sent under a tree scope; 0 of them the daemon's reads of tree state across the project, or not classed"}` + "\n"
	}
	historicalFailure := func(column string) string {
		const test = "TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask"
		return `{"Package":"` + store + `","Test":"` + test + `","Action":"output","Output":"migration_20261225235305_test.go:50: the store reads legion-legion-legion-2-implementer with EndKeptTask false (found false, error ERROR: column ` + column + ` does not exist (SQLSTATE 42703)), want true"}` + "\n" +
			`{"Package":"` + store + `","Test":"` + test + `","Action":"fail"}` + "\n"
	}
	failedStorePackages := strings.Replace(packages, `"Action":"pass"`, `"Action":"fail"`, 1)
	historicalBase := pass + recordPass + oldFailure("missing relation at 127.0.0.1:20413 in 14.1ms") + historicalFailure("d.task_launch") + failedStorePackages
	historicalMigrated := clone + pass + recordClone + recordPass + progress + failure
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
		{"identical failure with process log lines from parallel tests", processLog("2026/12/30 18:06:14") + base, clone + pass + recordClone + recordPass + progress + failure + processLog("2026/12/30 18:19:09.123456") + packages, "", "not covered: fails on the untouched v41.11.9 schema"},
		{"changed failure beside process log lines", processLog("2026/12/30 18:06:14") + base, clone + pass + recordClone + recordPass + processLog("2026/12/30 18:19:09") + oldFailure("missing column") + packages, "failure changed", ""},
		{"new failure", base, clone + writeFailure + recordClone + recordPass + failure + packages, store + "/TestOldWrite", ""},
		{"changed failure", base, clone + pass + recordClone + recordPass + oldFailure("missing column") + packages, "failure changed", ""},
		{"changed timestamped continuation of a failure", pass + recordPass + continuedFailure("relation does not exist") + packages,
			clone + pass + recordClone + recordPass + progress + continuedFailure("permission denied") + packages, "failure changed", ""},
		{"ordered historical failure", historicalBase, historicalMigrated + historicalFailure("d.task_launch") + failedStorePackages, "", "TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask not covered: fails on the untouched v41.11.9 schema"},
		{"ordered historical failure changed", historicalBase, historicalMigrated + historicalFailure("d.native_task_start_binding") + failedStorePackages, "TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask failure changed", ""},
		{"changed package failure", base, good + `{"Package":"` + record + `","Action":"output","Output":"testdb: drop the cloned database: lost connection"}` + "\n", "package failure changed", ""},
		{"missing outcome", base, clone + pass + recordClone + recordPass + packages, "has no migrated result", ""},
		{"no migrated clone", base, pass + recordPass + failure + packages, "no passing test against a candidate-migrated database", ""},
		{"empty baseline", packages, good, "UNKNOWN", ""},
		{"empty migrated run", base, packages, "UNKNOWN", ""},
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
	result, err := classifyMigration(table + "\n" + function + "\n" + trigger + "\n" + existing)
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
			result, err := classifyMigration(tc.sql)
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
	result, err := classifyMigration(taskwayMigration(t))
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

// gitRepository makes a git repository whose commits add the given files, one commit each, and makes
// it the working directory. Git reads no user or system configuration, so no user hook runs.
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

// TestGitFixturesIgnoreTheUsersHooks gives git a user configuration whose pre-commit hook fails: the
// fixture repository still commits.
func TestGitFixturesIgnoreTheUsersHooks(t *testing.T) {
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\necho a user hook ran >&2\nexit 1\n"), 0o755); err != nil {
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
// database. It returns the Go scan's bound and the replay's output, and the refusal.
func replayVerdict(t *testing.T, previous, harness, candidate string, sources map[string]string) (string, error) {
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
	databases := replayDatabases{store: build("rollback_catalog", previous)}
	if harness != "" {
		databases.harness = build("rollback_harness", harness)
	}
	part, err := classifyMigration(candidate)
	if err != nil {
		t.Fatal(err)
	}
	part.path = "candidate.up.sql"
	catalog := catalogOf([]migration{part})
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
		{name: "a trigger on a new table nothing reaches", previous: claimsTable, candidate: probeTrigger,
			accepted: []string{"trigger probe_block on public.probe (candidate.up.sql)"}},
		{name: "a child the previous release has", previous: claimsTable + "create table public.probe_child (token integer);", candidate: probeChild,
			refusal: []string{"referencing public.claims: the previous release has public.probe_child: create table"}},
		{name: "a delete of the parent", previous: claimsTable, candidate: probeChild, older: []string{"delete from claims where token = $1"},
			refusal: []string{"DELETE on public.claims at store/older.go:4:20"}},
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
			out, err := replayVerdict(t, tc.previous, tc.harness, tc.candidate, sources)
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
		{name: "a program os/exec runs that the check cannot name", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" +
				"import (\"os/exec\"; \"strings\")\n" +
				"func forget(name string) error { return exec.Command(strings.TrimSpace(name), \"prune\").Run() }\n"),
			refusal: []string{"an os/exec program the check cannot resolve (the result of strings.TrimSpace), which can be an SQL client at jobs/jobs.go:3:"}},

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
			refusal: []string{"a parameter of run, which jobs/jobs.go:4:14 uses as a value at jobs/jobs.go:3:42, which can write any table"}},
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
			sources: goJobs("package jobs\n\nimport (\"context\"; \"strings\"; pgx \"github.com/jackc/pgx/v5\")\n\n" +
				"func sqlText(s string) string { return \"'\" + strings.ReplaceAll(s, \"'\", \"\\\\'\") + \"'\" }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, note string) { _, _ = tx.Exec(ctx, \"delete from audit where note = \"+sqlText(note)) }\n"),
			refusal: []string{"the result of strings.ReplaceAll at jobs/jobs.go:5:"}},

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
			absent:  []string{"stopped following"}},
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
			absent:  []string{"stopped following"}},
		{name: "a list of strings code builds from itself without end, which only a call of a function value reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func sqlOf() string { return \"delete from audit\" }\nfunc pick(parts []string) func() string { _ = parts; return sqlOf }\n" +
				"func forget(ctx context.Context, tx pgx.Tx, parts []string) {\n\t_, _ = tx.Exec(ctx, pick(parts)())\n\tforget(ctx, tx, append([]string{\"x\"}, parts...))\n}\n" +
				"func start(ctx context.Context, tx pgx.Tx) { forget(ctx, tx, []string{\"a\"}) }\n"),
			accepted: []string{"the foreign key from public.probe_child to public.claims", "The Go scan reached a fixed point in"}},
		{name: "a string code builds from itself on both sides without end, which a call that sends SQL reads", previous: claimsTable, candidate: probeChild,
			sources: goJobs("package jobs\n" + sinkImports + "func forget(ctx context.Context, tx pgx.Tx) {\n\t_, _ = tx.Exec(ctx, \"delete from audit where token = '\"+grow(\"a\", 3)+\"'\")\n}\n" +
				"func grow(s string, n int) string {\n\tif n == 0 {\n\t\treturn s\n\t}\n\treturn grow(\"(\"+s+\")\", n-1)\n}\n"),
			refusal: []string{"a string that grows each round, as code builds it from itself without end at jobs/jobs.go:10:"},
			absent:  []string{"stopped following"}},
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
			refusal: []string{"a list or map whose element is set at runtime at jobs/jobs.go:10:2"}},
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
			sources: execJobs("; \"os\"", "\tpod, _ := os.Hostname()\n\treturn exec.Command(\"kubectl\", \"exec\", pod, \"--\", \"true\").Run()"),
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
