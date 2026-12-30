//go:build cgo

package main

import (
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"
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

// The statements of 20261230032324_taskway_runs_and_turn_ends.up.sql, the first migration on main
// whose triggers and foreign keys the release check had to judge.
const taskwayMigration = `create table taskway_runs (
  claim_token text primary key references claims (token) on delete cascade,
  generation bigint not null,
  recorded_at timestamptz not null
);
create trigger taskway_runs_tree_fence after insert or update or delete on taskway_runs
  for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger taskway_runs_truncate_fence before truncate on taskway_runs
  for each statement execute function legion_tree_fence();

create table taskway_turn_ends (
  session text not null,
  turn text not null,
  claim_token text not null references claims (token) on delete cascade,
  generation bigint not null,
  number bigint not null,
  record jsonb not null,
  recorded_at timestamptz not null,
  primary key (session, turn)
);

create index taskway_turn_ends_claim_token on taskway_turn_ends (claim_token);
create trigger taskway_turn_ends_tree_fence after insert or update or delete on taskway_turn_ends
  for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger taskway_turn_ends_truncate_fence before truncate on taskway_turn_ends
  for each statement execute function legion_tree_fence();`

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
		{"self reference", "create table claim_notes (id bigint primary key, parent bigint references claim_notes(id));", nil},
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
		"store/writes.go": "package store\n" +
			"const forget = `delete from claims where token = $1`\n" +
			"const empty = `truncate table archive.records, inbox`\n" +
			"const fold = `merge into audit a using inbox i on a.event = i.delivery when matched then delete`\n" +
			"const mark = `update claims set message_mark_at = $2, state = $3 where token = $1`\n" +
			"const save = `insert into inbox (delivery) values ($1) on conflict (delivery) do update set received = now()`\n" +
			"const drain = `with gone as (delete from outbox where id = $1 returning id) select id from gone`\n" +
			"const read = `select token from claims where state = 'ready'`\n",
		"store/writes_test.go": "package store\nconst reset = `delete from project_pauses`\n",
	}
	writes, err := previousWrites(sources)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, write := range writes {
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
	_, err := judgeTrigger(trigger, true)
	if err == nil || !strings.Contains(err.Error(), "trigger claims_probe on public.claims") || !strings.Contains(err.Error(), "previous release has public.claims") || !strings.Contains(err.Error(), trigger.SQL) {
		t.Fatalf("refusal = %v, want one naming the trigger, the table and the statement", err)
	}
	trigger.Name, trigger.Table = "rollback_probe", "rollback_probes"
	accepted, err := judgeTrigger(trigger, false)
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
			accepted, err := judgeForeignKey(fk, tc.childExists, tc.parent, tc.writes)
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
	result, err := classifyMigration(taskwayMigration)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.changes) != 0 || len(result.triggers) != 4 || len(result.foreignKeys) != 2 || len(result.indexes) != 1 {
		t.Fatalf("migration = %+v, want 4 trigger checks, 2 foreign key checks and 1 index check", result)
	}
	writes := []previousWrite{{Schema: "public", Table: "claims", Kind: "UPDATE", Column: "message_mark_at", At: "store/wake.go:84:21"}}
	claims := parentFacts{Exists: true, Schema: "public", Table: "claims", Columns: []string{"token"}}
	for _, trigger := range result.triggers {
		if _, err := judgeTrigger(trigger, false); err != nil {
			t.Error(err)
		}
	}
	for _, fk := range result.foreignKeys {
		if _, err := judgeForeignKey(fk, false, claims, writes); err != nil {
			t.Error(err)
		}
	}
}
