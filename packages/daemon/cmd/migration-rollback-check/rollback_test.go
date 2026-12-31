//go:build cgo

package main

import (
	"crypto/sha1"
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

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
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
		{"new table inline foreign key", "create table claim_notes (token text references claims(token));", "adds a FOREIGN KEY referencing public.claims"},
		{"new table foreign key constraint", "create table claim_notes (token text, foreign key (token) references claims(token));", "adds a FOREIGN KEY referencing public.claims"},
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
			suite, err := runReplayTests(io.Discard, tree, build, "", "", 0)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Errorf("runReplayTests = %v, want it to hold %q", err, tc.wantError)
			}
			if want := map[bool]int{false: 51, true: 102}[tc.recordNames]; len(suite.databases) != want {
				t.Errorf("runReplayTests read %d names, want %d", len(suite.databases), want)
			}
		})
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
		`: cannot classify migration statement: create trigger probe_fence .*\naccepted by record: the probe's audit$`),
	regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(recordedProbe+": public.probe adds a FOREIGN KEY referencing public.claims (previous release uses it at "+daemon+"/store/claims.go:3:") +
		`\d+\)\naccepted by record: the probe's audit$`),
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
// until a release shipped that migration. Its path, SHA-256 and six findings are those of
// taskwaySQL, the file that record's audit read.
var taskwayRecord = acceptedMigration{
	version:    20261230032324,
	path:       daemon + "/internal/store/migrations/20261230032324_taskway_runs_and_turn_ends.up.sql",
	fileSHA256: "ce29ea3004f7dfaea10dc98b7f820d91668845ebdfa24051a46cdede2fcdf990",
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

// taskwaySQL is a frozen copy of 20261230032324_taskway_runs_and_turn_ends.up.sql as legion-v42.0.24,
// the first published release to ship it, has it (blob 70cf357e): the file whose audit taskwayRecord
// holds. Since it is a copy, an edit of the embedded migration, such as a comment, does not change the
// fixture. Do not edit the copy, not even its comments or the link on its line 10 to a page that #19038
// deleted. An edit of the copy, of the SHA-256 that taskwayRecord holds, of taskwayBlobSHA256 or of
// taskwayBlobID fails TestEachShippedRecordMatchesItsMigrationAtThisCommit/the_taskway_record by design,
// which says which literals to restore or set (taskwayFixtureFixes). An edit of the copy alone or of the
// record's SHA-256 alone also fails TestEachShippedRecordMatchesItsMigrationAtThisCommit/another_path
// and TestEachShippedRecordAcceptsEachOfItsFindingsOnce/taskwayRecord. An edit of the copy also fails
// TestTheTaskwayFixtureCheckSaysWhichLiteralToSet, which holds the copy's SHA-256 and blob ID in
// constants of its own, whatever the other three literals hold.
const taskwaySQL = `-- 20261230032324_taskway_runs_and_turn_ends.up.sql — the daemon's record of an agent whose program the launcher runs.
--
-- taskway_turn_ends holds the ends of turns as the launcher sent them. Session and turn are the key,
-- because the launcher sends an end again until it has the daemon's answer.
--
-- Both tables carry the write fence of the claim's tree, as each table with a claim's rows does
-- (record/fence_test.go). It refuses a write only in a transaction that holds other trees.
--
-- Run the way back with every daemon sharing the database stopped, in reverse recorded application
-- order (docs/kubernetes/the-ways-back-a-rollback-runs.md). It drops both tables with what they hold,
-- and deletes this version from schema_version so a roll forward applies it again.
--
-- begin;
-- drop table if exists taskway_turn_ends;
-- drop table if exists taskway_runs;
-- delete from schema_version where version = 20261230032324;
-- commit;
create table taskway_runs (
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
  for each statement execute function legion_tree_fence();
`

// taskwayBlobSHA256 and taskwayBlobID name blob 70cf357e, which taskwaySQL copies: its SHA-256 and its
// git blob ID. taskwayRecord holds the SHA-256 in a literal of its own. taskwayFixtureFixes takes the
// copy to be the blob by its blob ID, against a constant of its own, and then names each of these three
// literals that differs from the copy.
const (
	taskwayBlobSHA256 = "ce29ea3004f7dfaea10dc98b7f820d91668845ebdfa24051a46cdede2fcdf990"
	taskwayBlobID     = "70cf357ee072c7dbb2b2b397c6e151bcb33a0807"
)

// gitBlobID is the ID that git gives a blob that holds text.
func gitBlobID(text string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(text), text)))
	return hex.EncodeToString(sum[:])
}

// taskwayFixtureFixes says which literals to restore or set when sql (taskwaySQL), recordSHA256
// (taskwayRecord's) and the two names of blob 70cf357e, blobSHA256 and blobID, do not all agree with
// blob 70cf357e, and returns "" when they do. It takes the copy to be the blob only when the copy's
// blob ID is the blob's, which it holds in its own constant blob. A copy that is not the blob is to be
// restored from it, and the advice names nothing else: the two SHA-256 literals can be checked only
// against the restored copy, and the function checks blobID, too, only once the copy is the blob, on
// the next run. When the copy is the blob, each of the other three that differs from it is to be set
// to the copy's value. So, while blob holds the ID of blob 70cf357e, for an edit of any one of the four
// literals, or of any several of them, the advice is right, and no advice leads to accepting an edited
// copy.
func taskwayFixtureFixes(sql, recordSHA256, blobSHA256, blobID string) string {
	// blob is the ID of blob 70cf357e, the released copy that the fixture pins. It is not taken from
	// blobID, so that a copy edited together with all three other literals is still not the blob. The
	// advice is right only while blob holds that ID. Set to another blob's ID, such as main's e16648e2,
	// the advice restores that blob; with another last character, "git show 70cf357e" changes nothing
	// and the advice loops; with other first eight characters, git show finds no object. The package
	// still fails after each such edit: TestTheTaskwayFixtureCheckSaysWhichLiteralToSet checks the copy
	// with constants of its own.
	const blob = "70cf357ee072c7dbb2b2b397c6e151bcb33a0807"
	name := blob[:8]
	sum, id := fileSum(sql), gitBlobID(sql)
	var fixes []string
	if id != blob {
		fixes = append(fixes, "taskwaySQL is not blob "+name+": restore it from the blob (git show "+name+"), then run the test again to check the other literals")
	} else {
		if id != blobID {
			fixes = append(fixes, "taskwayBlobID is wrong: set it to "+id+", the blob ID of taskwaySQL, which is blob "+name)
		}
		if sum != blobSHA256 {
			fixes = append(fixes, "taskwayBlobSHA256 is wrong: set it to "+sum+", the SHA-256 of blob "+name+", which taskwaySQL is by its blob ID")
		}
		if recordSHA256 != sum {
			fixes = append(fixes, "taskwayRecord's fileSHA256 is wrong: set it to "+sum+", the SHA-256 of blob "+name)
		}
	}
	if len(fixes) == 0 {
		return ""
	}
	return fmt.Sprintf("taskwaySQL has SHA-256 %s and blob ID %s, taskwayRecord holds %s, taskwayBlobSHA256 is %s and taskwayBlobID is %s. %s", sum, id, recordSHA256, blobSHA256, blobID, strings.Join(fixes, ". "))
}

// taskwayMigrations is what the fixture's tests read in place of migrations.All: taskwaySQL under
// its version and name.
var taskwayMigrations = []migrations.Migration{{
	Version: 20261230032324,
	Name:    "20261230032324_taskway_runs_and_turn_ends.up.sql",
	SQL:     taskwaySQL,
}}

// thisCommit and taskwayCopy name the migrations that a record is compared with: those this commit
// embeds, and taskwayMigrations.
const (
	thisCommit  = "the migrations this commit embeds"
	taskwayCopy = "taskwaySQL, the frozen copy of blob 70cf357e of legion-v42.0.24"
)

// recordMismatches lists each way record differs from the migration of its version in all, which from
// names.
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
// hold no record, so the test also compares taskwayRecord with taskwayMigrations, which it matches,
// and that record with another version, path or SHA-256, which the comparison must each refuse. The
// subtest of the unchanged record first checks that taskwaySQL, taskwayRecord and the two names of blob
// 70cf357e agree, and when they do not, says which literal to restore or set.
func TestEachShippedRecordMatchesItsMigrationAtThisCommit(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled-in records: %d", len(acceptedMigrations))
	for _, record := range acceptedMigrations {
		for _, problem := range recordMismatches(thisCommit, all, record) {
			t.Error(problem)
		}
	}
	t.Run("the taskway record", func(t *testing.T) {
		if fixes := taskwayFixtureFixes(taskwaySQL, taskwayRecord.fileSHA256, taskwayBlobSHA256, taskwayBlobID); fixes != "" {
			t.Fatal(fixes)
		}
		if problems := recordMismatches(taskwayCopy, taskwayMigrations, taskwayRecord); len(problems) > 0 {
			t.Errorf("mismatches = %q, want none", problems)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*acceptedMigration)
		want   string
	}{
		{"another version", func(r *acceptedMigration) { r.version = 20990101000000 }, "record 20990101000000 names a version not in " + taskwayCopy},
		{"another path", func(r *acceptedMigration) { r.path = recordedProbe }, "record 20261230032324 names " + recordedProbe + ", want "},
		{"another SHA-256", func(r *acceptedMigration) { r.fileSHA256 = fileSum(probeSQL) }, "record 20261230032324 holds SHA-256 " + fileSum(probeSQL) + ", want "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := taskwayRecord
			tc.change(&record)
			problems := recordMismatches(taskwayCopy, taskwayMigrations, record)
			if len(problems) != 1 || !strings.HasPrefix(problems[0], tc.want) {
				t.Errorf("mismatches = %q, want %q", problems, tc.want)
			}
		})
	}
}

// TestTheTaskwayFixtureCheckSaysWhichLiteralToSet runs taskwayFixtureFixes on taskwaySQL, and on a copy
// with the edit #19038 made to the migration's line 10, with none, one or several of the other three
// literals changed, and wants each message in full. Those three inputs, and each SHA-256 and blob ID
// the messages hold, are this test's own constants, not taskwayRecord's fileSHA256, taskwayBlobSHA256
// or taskwayBlobID. That is on purpose: the constants check the copy a second time, so an edit of
// taskwaySQL fails this test (its count of the link, or its case "all four agree") whatever the
// fixture's other literals hold. With blob in place, a test that took them from the fixture would still
// fail on an edit of the copy. What these constants add is that their check does not depend on blob,
// the constant in taskwayFixtureFixes: an edit of blob, alone or with the copy, also fails this test.
func TestTheTaskwayFixtureCheckSaysWhichLiteralToSet(t *testing.T) {
	t.Parallel()
	const (
		blobSum   = "ce29ea3004f7dfaea10dc98b7f820d91668845ebdfa24051a46cdede2fcdf990"
		blobID    = "70cf357ee072c7dbb2b2b397c6e151bcb33a0807"
		editedSum = "21da329194fda9fb105f896f6c7ae3f117a5ab0db3d6d4a489bc3a9ef83bf70a"
		editedID  = "e16648e2104d68fb9bb0d07888b976a74d169433"
		otherSum  = "ce29ea3004f7dfaea10dc98b7f820d91668845ebdfa24051a46cdede2fcdf991"
		otherID   = "70cf357ee072c7dbb2b2b397c6e151bcb33a0808"
		restore   = "taskwaySQL is not blob 70cf357e: restore it from the blob (git show 70cf357e), then run the test again to check the other literals"
		setID     = "taskwayBlobID is wrong: set it to " + blobID + ", the blob ID of taskwaySQL, which is blob 70cf357e"
		setSum    = "taskwayBlobSHA256 is wrong: set it to " + blobSum + ", the SHA-256 of blob 70cf357e, which taskwaySQL is by its blob ID"
		setRecord = "taskwayRecord's fileSHA256 is wrong: set it to " + blobSum + ", the SHA-256 of blob 70cf357e"
	)
	link := " (docs/kubernetes/the-ways-back-a-rollback-runs.md)"
	if n := strings.Count(taskwaySQL, link); n != 1 {
		t.Fatalf("taskwaySQL holds the link of line 10 %d times, want 1", n)
	}
	edited := strings.Replace(taskwaySQL, link, "", 1)
	head := func(sum, id, record, bs, bi string) string {
		return "taskwaySQL has SHA-256 " + sum + " and blob ID " + id + ", taskwayRecord holds " + record + ", taskwayBlobSHA256 is " + bs + " and taskwayBlobID is " + bi + ". "
	}
	for _, tc := range []struct {
		name, sql, record, blobSHA256, blobID, want string
	}{
		{"all four agree", taskwaySQL, blobSum, blobSum, blobID, ""},
		{"the copy changed", edited, blobSum, blobSum, blobID, head(editedSum, editedID, blobSum, blobSum, blobID) + restore},
		{"the record changed", taskwaySQL, editedSum, blobSum, blobID, head(blobSum, blobID, editedSum, blobSum, blobID) + setRecord},
		{"the copy and the record changed to agree", edited, editedSum, blobSum, blobID, head(editedSum, editedID, editedSum, blobSum, blobID) + restore},
		{"taskwayBlobSHA256 changed alone", taskwaySQL, blobSum, otherSum, blobID, head(blobSum, blobID, blobSum, otherSum, blobID) + setSum},
		{"taskwayBlobID changed alone", taskwaySQL, blobSum, blobSum, otherID, head(blobSum, blobID, blobSum, blobSum, otherID) + setID},
		{"both names changed", taskwaySQL, blobSum, otherSum, otherID, head(blobSum, blobID, blobSum, otherSum, otherID) + setID + ". " + setSum},
		{"the copy and taskwayBlobSHA256 changed to agree", edited, blobSum, editedSum, blobID, head(editedSum, editedID, blobSum, editedSum, blobID) + restore},
		{"the copy and taskwayBlobID changed to agree", edited, blobSum, blobSum, editedID, head(editedSum, editedID, blobSum, blobSum, editedID) + restore},
		{"the copy and the record and taskwayBlobSHA256 changed to agree", edited, editedSum, editedSum, blobID, head(editedSum, editedID, editedSum, editedSum, blobID) + restore},
		{"the copy and the other three changed to agree", edited, editedSum, editedSum, editedID, head(editedSum, editedID, editedSum, editedSum, editedID) + restore},
		{"the record and taskwayBlobID changed", taskwaySQL, otherSum, blobSum, otherID, head(blobSum, blobID, otherSum, blobSum, otherID) + setID + ". " + setRecord},
		{"the record and taskwayBlobSHA256 changed", taskwaySQL, otherSum, otherSum, blobID, head(blobSum, blobID, otherSum, otherSum, blobID) + setSum + ". " + setRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := taskwayFixtureFixes(tc.sql, tc.record, tc.blobSHA256, tc.blobID); got != tc.want {
				t.Errorf("taskwayFixtureFixes =\n%s\nwant\n%s", got, tc.want)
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
			err := check(io.Discard, "HEAD~1", "HEAD", false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("check = %v, want the refusal %q", err, tc.want)
			}
		})
	}
}

// TestEachShippedRecordAcceptsEachOfItsFindingsOnce runs check, with -replay, on a candidate that adds
// a record's migration, with that record alone and a previous commit whose daemon reads claims. For a
// compiled-in record the migration is the one this commit embeds; for taskwayRecord it is taskwaySQL.
// The record accepts each finding it lists, each on a line of its own, and the check goes on to the
// replay. The test runs for each compiled-in record and for taskwayRecord, whose six findings are the
// taskway migration's four triggers and two foreign keys, so it still runs a record while accepted.go
// holds none.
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
		gitRepository(t, claimsReader, map[string]string{record.path: list[i].SQL})
		record.previous = []string{commitAt(t, "HEAD~1")}
		useRecords(t, record)
		t.Setenv("LEGION_TEST_PG_DSN", "")
		var out strings.Builder
		err := check(&out, "HEAD~1", "HEAD", true)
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
	t.Run("taskwayRecord", func(t *testing.T) { run(t, taskwayCopy, taskwayMigrations, taskwayRecord) })
}

// TestARecordDoesNotAcceptItsBytesUnderAnotherName runs check on a candidate that adds the recorded
// migration and a copy of its bytes under another name: the record accepts only the file it names.
func TestARecordDoesNotAcceptItsBytesUnderAnotherName(t *testing.T) {
	const copied = daemon + "/internal/store/migrations/20990101000002_probe_copy.up.sql"
	gitRepository(t, claimsReader, map[string]string{recordedProbe: probeSQL, copied: probeSQL})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	err := check(io.Discard, "HEAD~1", "HEAD", false)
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
			useRecords(t, probeRecord(probeSQL))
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
	err := check(&out, "HEAD~1", "HEAD", false)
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
