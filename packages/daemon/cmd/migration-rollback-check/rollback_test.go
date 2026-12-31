//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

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

// commitAt is the commit ref names in the working directory's repository.
func commitAt(t *testing.T, ref string) string {
	t.Helper()
	commit, err := git("rev-parse", "--verify", ref)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(commit))
}

// claimsReader is a previous release whose daemon reads the claims table.
var claimsReader = map[string]string{daemon + "/store/claims.go": "package store\n\nconst read = `select token from claims where token = $1`\n"}

// recordedProbe is the migration the test records name.
const recordedProbe = daemon + "/internal/store/migrations/20990101000000_probe.up.sql"

// probeSQL draws both kinds of refusal the taskway migration draws: a trigger the check cannot
// classify, and a foreign key to claims, a table the previous release reads.
const probeSQL = "create table probe (claim_token text primary key references claims (token) on delete cascade);\n" +
	"create trigger probe_fence after insert on probe for each row execute function probe_fence();\n"

// acceptedProbeRefusals match each refusal of probeSQL followed by the reason of probeRecord.
var acceptedProbeRefusals = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^migration ` + regexp.QuoteMeta(recordedProbe) +
		`: cannot classify migration statement: create trigger probe_fence .*\naccepted by record: the probe's audit$`),
	regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(recordedProbe+": public.probe adds a FOREIGN KEY referencing public.claims (previous release uses it at "+daemon+"/store/claims.go:3:") +
		`\d+\)\naccepted by record: the probe's audit$`),
}

// fileSum is the hex SHA-256 of text.
func fileSum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// probeRecord is a record of recordedProbe with the bytes sql, whose audit read the previous commits.
func probeRecord(sql string, previous ...string) acceptedMigration {
	return acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql), previous: previous, reason: "the probe's audit"}
}

// useRecords makes records the check's compiled-in records until the test ends.
func useRecords(t *testing.T, records ...acceptedMigration) {
	t.Helper()
	shipped := acceptedMigrations
	t.Cleanup(func() { acceptedMigrations = shipped })
	acceptedMigrations = records
}

// assertProbeRefused fails t unless check refused probeSQL as it does without a record.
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

// TestARecordWhoseFileTheCandidateLacksFailsTheCheck runs check on a candidate that does not have the
// recorded migration: the check fails and names the record.
func TestARecordWhoseFileTheCandidateLacksFailsTheCheck(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{daemon + "/internal/store/migrations/20990101000001_probe_note.up.sql": "create table probe_note (note text);\n"})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	err := check(io.Discard, "HEAD~1", "HEAD", false)
	if want := "record 20990101000000 names " + recordedProbe + ", which candidate " + commitAt(t, "HEAD") + " does not have"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want the refusal %q", err, want)
	}
}

// TestARecordWhosePathTheCandidateHoldsAsADirectoryFailsTheCheck runs check on a candidate that holds a
// directory, not a file, at the recorded path: the check fails as it does when the path is absent.
func TestARecordWhosePathTheCandidateHoldsAsADirectoryFailsTheCheck(t *testing.T) {
	gitRepository(t, claimsReader, map[string]string{recordedProbe + "/probe.sql": probeSQL})
	useRecords(t, probeRecord(probeSQL, commitAt(t, "HEAD~1")))
	err := check(io.Discard, "HEAD~1", "HEAD", false)
	if want := "record 20990101000000 names " + recordedProbe + ", which candidate " + commitAt(t, "HEAD") + " does not have as a regular file"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("check = %v, want the refusal %q", err, want)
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

// TestTheShippedRecordMatchesItsMigrationAtThisCommit reads the migration each compiled-in record
// names from the migrations this commit embeds: its path and SHA-256 are the record's.
func TestTheShippedRecordMatchesItsMigrationAtThisCommit(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if len(acceptedMigrations) == 0 {
		t.Fatal("no compiled-in record, want the record of 20261230032324_taskway_runs_and_turn_ends")
	}
	for _, record := range acceptedMigrations {
		i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == record.version })
		if i < 0 {
			t.Errorf("record %d names a version this commit does not embed", record.version)
			continue
		}
		if path := daemon + "/internal/store/migrations/" + all[i].Name; path != record.path {
			t.Errorf("record %d names %s, want %s", record.version, record.path, path)
		}
		if sum := fileSum(all[i].SQL); sum != record.fileSHA256 {
			t.Errorf("record %d holds SHA-256 %s, want %s, the SHA-256 of %s at this commit", record.version, record.fileSHA256, sum, all[i].Name)
		}
	}
}
