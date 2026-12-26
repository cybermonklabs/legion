package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type wantProof struct {
	relation, kind    string
	holders           []string
	phase             string
	bound             time.Duration
	logged            string
	indexBuildTimeout time.Duration
	budget            time.Duration
}

func provenRetry(t *testing.T, result migrationResult, want wantProof) *runResult {
	t.Helper()
	if len(result.Report.Failures) > 0 {
		t.Fatalf("the migration's runs failed: %v", result.Report.Failures)
	}
	budget := cmp.Or(want.budget, proofMinBudget)
	if os.Getenv(productionBudgetVariable) == "1" {
		budget = 0
	}
	var proof *runResult
	for i := range result.Runs {
		run := &result.Runs[i]
		for j, child := range run.Children {
			var wantIndex, wantBudget time.Duration
			if run.Options.ExpectRetries && j == 0 {
				wantIndex, wantBudget = want.indexBuildTimeout, budget
			}
			if child.IndexBuildTimeout != wantIndex || child.RetryBudget != wantBudget {
				t.Errorf("run %s's child %s set the index build bound %s and the retry budget %s, want %s and %s: only a proof's first child leaves production's settings",
					run.Options.label(), child.Label, child.IndexBuildTimeout, child.RetryBudget, wantIndex, wantBudget)
			}
		}
		if !run.Options.ExpectRetries {
			continue
		}
		if proof != nil {
			t.Fatalf("the runs hold two retry proofs, %s and %s; want one", proof.Options.label(), run.Options.label())
		}
		proof = run
	}
	if proof == nil {
		t.Fatal("no run proved the retry")
	}
	o := proof.Options
	if o.Relation.Name != want.relation || want.kind != "" && o.Relation.Kind != want.kind || !slices.Equal(o.Holders, want.holders) {
		t.Fatalf("the proof held %v on %s %s; want %v on %s %s", o.Holders, o.Relation.kindName(), o.Relation.Name, want.holders, relationInfo{Kind: want.kind}.kindName(), want.relation)
	}
	if len(proof.Failures) > 0 || !proof.Retried {
		t.Fatalf("the proof failed %v, retried %t; want no failure and a retry", proof.Failures, proof.Retried)
	}
	retry := proof.Retry
	if retry == nil || retry.Attempts < 3 || len(retry.Distinct) != retry.Attempts || !retry.Exhausted || retry.Exit == 0 || retry.Elapsed <= 0 ||
		!slices.Equal(retry.Phases, []string{want.phase}) || retry.Terminal.Budget != cmp.Or(budget, pgmigrate.LockTimeoutRetryBudget) {
		t.Fatalf("the first child's retry evidence is %+v; want at least three distinct attempts in its %s phase to the refusal of the proof's own budget, and a non-zero exit", retry, want.phase)
	}
	if len(retry.Contention) != retry.Attempts {
		t.Fatalf("independent holder contention covered %d of %d attempts: %+v", len(retry.Contention), retry.Attempts, retry.Contention)
	}
	for _, attempt := range retry.Distinct {
		if !slices.ContainsFunc(retry.Contention, func(wait attemptContention) bool {
			return wait.Attempt == attempt.Attempt && wait.PID != 0 && wait.Holder != 0 && !clearedTransaction(wait.Transaction)
		}) {
			t.Errorf("attempt %d has no independent holder-induced wait: %+v", attempt.Attempt, retry.Contention)
		}
	}
	if !slices.ContainsFunc(retry.Bounds, func(b phaseBound) bool { return b.Phase == want.phase && b.Known && b.Bound == want.bound }) {
		t.Errorf("the attempts' effective bounds are %v, want %s in the %s phase", retry.Bounds, want.bound, want.phase)
	}
	if slices.ContainsFunc(retry.RunnerLogged, func(logged string) bool { return logged != want.logged }) {
		t.Errorf("the runner's log names lock_timeout %v for the attempts, want %s each, kept apart from the effective bound", retry.RunnerLogged, want.logged)
	}
	if len(proof.Children) != 2 || proof.Children[0].Exit == 0 || proof.Children[1].Exit != 0 || proof.Children[0].Application == proof.Children[1].Application {
		t.Fatalf("the proof's children are %+v; want the failed child, then a fresh process that completed", proof.Children)
	}
	return proof
}

func versionCommit(t *testing.T, run *runResult, m pgmigrate.Migration) []auditRow {
	t.Helper()
	commits := slices.DeleteFunc(slices.Clone(run.Audit), func(a auditRow) bool { return a.Version != int64(m.Version) })
	if len(commits) == 0 {
		t.Fatalf("the commit audit read no transaction that recorded version %d", m.Version)
	}
	if commits[0].PID == 0 || slices.ContainsFunc(commits, func(a auditRow) bool { return a.Transaction != commits[0].Transaction }) {
		t.Errorf("the version was recorded by more than one transaction: %+v", commits)
	}
	return commits
}

func holdsAt(commit []auditRow, relation relationInfo, mode string) bool {
	return slices.ContainsFunc(commit, func(a auditRow) bool { return a.Relation == relation.OID && a.Mode == mode && a.Granted })
}

func waitedFor(run *runResult, relation, mode string) int {
	waited := map[string]bool{}
	for _, tx := range run.Transactions {
		if slices.ContainsFunc(tx.Locks, func(l observedLock) bool {
			return (l.Relation == relation || l.Object == relation) && l.Mode == mode && !l.Granted && l.WaitStart != nil
		}) {
			waited[tx.Transaction] = true
		}
	}
	return len(waited)
}

func milliseconds(d time.Duration) string { return fmt.Sprintf("%dms", d.Milliseconds()) }

// Each row's holder keeps every attempt waiting in the phase and under the bound that the row
// names, apart from the lock_timeout that the runner's log names:
//
//   - transactional_first_lock: the reader and the writer block none of the statements, so an ACCESS
//     EXCLUSIVE holder blocks the runner's SHARE UPDATE EXCLUSIVE first lock, before the runner sends
//     the migration's SQL. The migration declares a replaces identity, which its row records.
//   - alter_index_rename_statement: a session holding the index's pg_class row FOR UPDATE blocks the
//     rename itself, after the first lock on its table was granted, under the migration's own 500 ms.
//   - concurrent_index_build, concurrent_index_drop: the writer blocks the build or the drop, whose
//     bound the proof's invocation alone shortens. The fresh child runs under production's.
func TestTheRunnerExhaustsItsRetryBudgetUnderAHolderThenAFreshRunCompletes(t *testing.T) {
	replaced := pgmigrate.Identity{Name: "20261207130000_things_vacuum.up.sql", Checksum: strings.Repeat("a", 64)}
	for _, row := range []struct {
		name, file, sql string
		setupSQL        string
		want            wantProof
		sqlLock         string
		recorded        pgmigrate.Identity
		index           string
		dropped         string
	}{
		{
			name:     "transactional_first_lock",
			file:     replaced.Name,
			sql:      "-- replaces: " + replaced.String() + "\nset local lock_timeout = '500ms';\nalter table things set (autovacuum_enabled = false);\n",
			want:     wantProof{relation: "things", kind: "r", holders: []string{holdAccessExclusive}, phase: phaseFirstLock, bound: pgmigrate.FirstLockTimeout, logged: milliseconds(pgmigrate.FirstLockTimeout)},
			recorded: replaced,
		},
		{
			name:    "alter_index_rename_statement",
			file:    "20261207140000_things_key.up.sql",
			sql:     "set local lock_timeout = '500ms';\nalter index things_pkey rename to things_key;\n",
			want:    wantProof{relation: "things_pkey", kind: "i", holders: []string{holdCatalogRow}, phase: phaseSQL, bound: 500 * time.Millisecond, logged: milliseconds(pgmigrate.LockTimeout)},
			sqlLock: "ShareUpdateExclusiveLock",
		},
		{
			name: "concurrent_index_build",
			file: "20261207150000_things_kind.up.sql",
			sql:  "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);\n",
			want: wantProof{relation: "things", kind: "r", holders: []string{holdRead, holdWrite}, phase: phaseIndexBuild, bound: proofIndexBuildTimeout,
				logged: milliseconds(proofIndexBuildTimeout), indexBuildTimeout: proofIndexBuildTimeout},
			index: "things_kind",
		},
		{
			name:     "concurrent_matview_index_build",
			file:     "20261207150001_saved_id.up.sql",
			sql:      "-- pgmigrate:non-transactional\ncreate index concurrently if not exists saved_id on saved(id);\n",
			setupSQL: "create materialized view saved as select 1 as id;\n",
			want: wantProof{relation: "saved", kind: "m", holders: []string{holdAccessExclusive}, phase: phaseIndexBuild, bound: proofIndexBuildTimeout,
				logged: milliseconds(proofIndexBuildTimeout), indexBuildTimeout: proofIndexBuildTimeout},
			index: "saved_id",
		},
		{
			name: "concurrent_index_drop",
			file: "20261207160000_drop_messages_body.up.sql",
			sql:  "-- pgmigrate:non-transactional\ndrop index concurrently if exists messages_body;\n",
			setupSQL: fmt.Sprintf(`create index messages_body on messages (body);
				create function retry_index_drop_audit() returns trigger language plpgsql as $audit$
				begin
					if to_regclass('%s') is not null then
						insert into %s (at, pid, transaction, version, granted, locktype, object)
						select clock_timestamp(), l.pid, l.virtualtransaction, new.version, true,
							case when to_regclass('messages_body') is null then 'index absent' else 'index present' end,
							'messages_body'
						from pg_locks l
						where l.pid = pg_backend_pid() and l.locktype = 'virtualxid' and l.granted;
					end if;
					return null;
				end $audit$;
				create constraint trigger retry_index_drop_audit after insert on %s
					deferrable initially deferred for each row execute function retry_index_drop_audit();`,
				auditTable, auditTable, versionTable),
			want: wantProof{relation: "messages", kind: "r", holders: []string{holdRead, holdWrite}, phase: phaseConcurrentDrop, bound: proofIndexBuildTimeout,
				logged: milliseconds(proofIndexBuildTimeout), indexBuildTimeout: proofIndexBuildTimeout},
			dropped: "messages_body",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			judging := startAdded(t, row.file, row.sql, row.setupSQL)
			t.Parallel()
			ctx := judgingContext(t)
			result, c, applied, added := judging.finish(t)
			if !result.Report.passed() {
				t.Errorf("a verdict did not pass: %+v", result.Report)
			}
			proof := provenRetry(t, result, row.want)
			commit := versionCommit(t, proof, added)
			if row.index != "" || row.dropped != "" {
				committingPID := commit[0].PID
				if !slices.Contains(proof.Children[1].Backends, committingPID) || slices.Contains(proof.Children[0].Backends, committingPID) {
					t.Errorf("the concurrent restart's committing backend %d was not independently identified by its own census alone: first=%v restart=%v",
						committingPID, proof.Children[0].Backends, proof.Children[1].Backends)
				}
			}
			if row.sqlLock != "" && !holdsAt(commit, proof.Options.Relation, row.sqlLock) {
				t.Errorf("the fresh child's commit holds no %s on %s, the migration's own statement's: %+v", row.sqlLock, proof.Options.Relation.Name, commit)
			}
			audited := func(types ...string) []auditRow {
				return slices.DeleteFunc(slices.Clone(proof.Audit), func(a auditRow) bool { return !slices.Contains(types, a.LockType) })
			}
			builds := audited("index target")
			switch {
			case row.dropped != "":
				drops := audited("index absent", "index present")
				if len(drops) != 1 || drops[0].LockType != "index absent" || drops[0].Object != row.dropped ||
					drops[0].PID != commit[0].PID || drops[0].Transaction != commit[0].Transaction {
					t.Errorf("the proof's index-drop audit read %+v; want %s absent in the fresh child's version transaction %+v", drops, row.dropped, commit[0])
				}
				if len(builds) != 0 {
					t.Errorf("the concurrent drop finished index builds %+v; want none", builds)
				}
			case row.index != "":
				if len(builds) != 1 || builds[0].Object != row.index || builds[0].Relation != proof.Options.Relation.OID || builds[0].PID == 0 {
					t.Errorf("the proof's index audit read the finished builds %+v; want one, of %s on %s, the fresh child's", builds, row.index, proof.Options.Relation.Name)
				}
			case row.recorded != (pgmigrate.Identity{}):
				conn, err := c.server.connect(ctx, applied)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close(ctx)
				var name, checksum, text string
				if err := conn.QueryRow(ctx, "select name, checksum, applied_checksum from "+versionTable+" where version = $1", added.Version).Scan(&name, &checksum, &text); err != nil {
					t.Fatal(err)
				}
				if name != row.recorded.Name || checksum != row.recorded.Checksum || text != added.Checksum {
					t.Errorf("the version row records %s sha256:%s, applied sha256:%s; want the replaced identity %s, applied the file's own sha256:%s", name, checksum, text, row.recorded, added.Checksum)
				}
			}
		})
	}
	t.Parallel()
}

func TestRetryProofHoldsUpdatedTableNotForeignKeyNeighbors(t *testing.T) {
	judging := startAdded(t, "20261207170000_fill_things.up.sql",
		"set local lock_timeout = '500ms'; update things set kind = 'filled';\n", `
		alter table things add column person_email text references people (email);
		create table alpha_child (thing_id bigint references things (id));
		insert into people (email) values ('owner@example.invalid');
		insert into things (kind, person_email) values ('empty', 'owner@example.invalid');
		insert into alpha_child (thing_id) select id from things;
	`)
	t.Parallel()
	result, _, _, added := judging.finish(t)
	people := slices.IndexFunc(result.Selection.Kept, func(r relationInfo) bool { return r.Name == "people" })
	things := slices.IndexFunc(result.Selection.Kept, func(r relationInfo) bool { return r.Name == "things" })
	if people < 0 || things <= people {
		t.Fatalf("the kept relations are %+v; want people before things so the earlier foreign-key neighbor can expose a wrong blocker", result.Selection.Kept)
	}
	if !result.Report.passed() {
		t.Fatalf("the non-key update does not pass all five verdicts: %+v", result.Report)
	}
	proof := provenRetry(t, result, wantProof{relation: "things", kind: "r", holders: []string{holdAccessExclusive}, phase: phaseSQL, bound: 500 * time.Millisecond, logged: milliseconds(pgmigrate.LockTimeout)})
	if commit := versionCommit(t, proof, added); !holdsAt(commit, proof.Options.Relation, "RowExclusiveLock") {
		t.Errorf("the proof's version commit does not hold the update's ROW EXCLUSIVE on things: %+v", commit)
	}
}

// A fill whose own bound is 10 s, the longest that a proof takes, gets a budget for three attempts at
// it. One whose bound is above that, none, or unknown fails with no proof.
func TestTheProofsBudgetFollowsTheMigrationsLongestBound(t *testing.T) {
	fill := func(bound string) string {
		return "set local lock_timeout = '" + bound + "';\nupdate things set kind = 'filled';\n"
	}
	t.Run("ten_seconds", func(t *testing.T) {
		judging := startAdded(t, "20261207180000_fill_at_10s.up.sql", fill("10s"), "")
		judging.awaitProof(t, "things")
		t.Parallel()
		result, _, _, _ := judging.finish(t)
		if !result.Report.passed() {
			t.Errorf("the fill at 10 s does not pass: %+v", result.Report)
		}
		proof := provenRetry(t, result, wantProof{relation: "things", kind: "r", holders: []string{holdAccessExclusive}, phase: phaseSQL, bound: 10 * time.Second,
			logged: milliseconds(pgmigrate.LockTimeout), budget: 40 * time.Second})
		if proof.Retry.Attempts != 3 && os.Getenv(productionBudgetVariable) != "1" {
			t.Errorf("the proof made %d attempts, want 3", proof.Retry.Attempts)
		}
	})
	t.Run("explicit_bound_without_existing_requests", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, sql, bound string
		}{
			{"new_table", "set local lock_timeout = '20s';\ncreate table made (id int);\n", "20s"},
			{"replaced_before_fill", "set local lock_timeout = '20s';\nset local lock_timeout = '500ms';\nupdate things set kind = 'filled';\n", "20s"},
			{"no_relation", "set local lock_timeout = '20s';\nselect 1;\n", "20s"},
			{"new_table_without_bound", "set local lock_timeout = '0';\ncreate table made (id int);\n", "0s"},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				result, _, _, _ := judgeAdded(t, "20261207190000_explicit_bound.up.sql", row.sql, "")
				if result.Report.passed() || len(result.Report.Failures) != 1 {
					t.Fatalf("the explicit bound %s passed %t with failures %q; want one bound refusal", row.bound, result.Report.passed(), result.Report.Failures)
				}
				if slices.ContainsFunc(result.Runs, func(r runResult) bool { return r.Options.ExpectRetries }) {
					t.Error("an explicit refused bound ran a retry proof")
				}
				for _, want := range []string{"lock_timeout", row.bound, "remedy: a lock_timeout of 10s or less"} {
					if !strings.Contains(result.Report.Failures[0], want) {
						t.Errorf("the bound refusal %q does not name %q", result.Report.Failures[0], want)
					}
				}
				if len(result.Runs) != 0 {
					t.Errorf("the refused bound started %d runs, want none", len(result.Runs))
				}
				for _, v := range result.Report.verdicts() {
					if v.Verdict.passed() {
						t.Errorf("the unexercised %s verdict passed: %+v", v.Rule, *v.Verdict)
					}
				}
			})
		}
		t.Run("new_table_at_limit", func(t *testing.T) {
			t.Parallel()
			result, _, _, _ := judgeAdded(t, "20261207190000_explicit_bound.up.sql",
				"set local lock_timeout = '10s';\ncreate table made (id int);\n", "")
			if !result.Report.passed() {
				t.Fatalf("a new table at the allowed bound failed: %+v", result.Report)
			}
			if slices.ContainsFunc(result.Runs, func(r runResult) bool { return r.Options.ExpectRetries }) {
				t.Error("a new table with no existing relation ran a retry proof")
			}
		})
	})
	for _, row := range []struct{ name, sql, bound string }{
		{"twenty_seconds", fill("20s"), "a lock_timeout of 20s"},
		{"no_bound", fill("0"), "a lock_timeout of 0s, which is no bound"},
		{"unknown", "select set_config('lock_timeout', '600ms', true);\nupdate things set kind = 'filled';\n", "an unknown lock_timeout"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			result, _, _, _ := judgeAdded(t, "20261207190000_fill.up.sql", row.sql, "")
			if slices.ContainsFunc(result.Runs, func(r runResult) bool { return r.Options.ExpectRetries }) {
				t.Error("the job ran a retry proof under the refused bound")
			}
			if result.Report.passed() || len(result.Report.Failures) != 1 {
				t.Fatalf("the failures are %q, passed %t; want one, the refused bound", result.Report.Failures, result.Report.passed())
			}
			for _, want := range []string{`"update things set kind = 'filled'`, row.bound, "remedy: a lock_timeout of 10s or less"} {
				if !strings.Contains(result.Report.Failures[0], want) {
					t.Errorf("the refusal %q does not name %s", result.Report.Failures[0], want)
				}
			}
			if len(result.Runs) != 0 {
				t.Errorf("the refused bound started %d runs, want none", len(result.Runs))
			}
			for _, v := range result.Report.verdicts() {
				if v.Verdict.passed() {
					t.Errorf("the unexercised %s verdict passed: %+v", v.Rule, *v.Verdict)
				}
			}
		})
	}
	t.Parallel()
}

func retryBudgetRecords(overshoot bool) []map[string]any {
	const name = "20261207150000_things_kind.up.sql"
	reason := (&pgmigrate.LockTimeoutError{
		Migration: name, NonTransactional: true, Timeout: time.Second,
		Err: &pgconn.PgError{Code: "55P03", Message: "canceling statement due to lock timeout"},
	}).Error()
	var records []map[string]any
	pause := pgmigrate.LockTimeoutRetryPause
	var spent time.Duration
	for number := 1; ; number++ {
		spent += time.Second
		record := map[string]any{
			"msg": retryPauseMessage, "migration": name, "attempt": number,
			"lock_timeout": "1000ms", "reason": reason, "spent": spent,
			"budget": pgmigrate.LockTimeoutRetryBudget,
		}
		if spent+pause > pgmigrate.LockTimeoutRetryBudget {
			if overshoot {
				record = maps.Clone(records[len(records)-1])
				record["msg"], record["spent"] = retryOvershootMessage, pgmigrate.LockTimeoutRetryBudget+time.Second
				delete(record, "pause")
			} else {
				record["msg"] = retryBudgetMessage
			}
			records = append(records, record)
			return append(records, map[string]any{
				"msg":   applyFailed,
				"error": fmt.Sprintf("after %d attempts: %s", record["attempt"], reason),
			})
		}
		record["pause"] = pause
		records = append(records, record)
		spent += pause
		pause = min(2*pause, pgmigrate.LockTimeoutRetryPauseMax)
	}
}

func childFromRetryRecords(t *testing.T, records []map[string]any) childRun {
	t.Helper()
	var output bytes.Buffer
	for _, record := range records {
		if err := json.NewEncoder(&output).Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	attempts, final, completionError := readChildLog(output.String())
	return childRun{Exit: 1, Attempts: attempts, Error: final, CompletionError: completionError, Output: output.String()}
}

func TestRetryBudgetExhaustionCountsDistinctAttempts(t *testing.T) {
	t.Parallel()
	const name = "20261207150000_things_kind.up.sql"
	for _, row := range []struct {
		name          string
		overshoot     bool
		transactional bool
		runDeadline   bool
		cleanup       bool
	}{
		{name: "non_transactional_budget_refusal"},
		{name: "non_transactional_pause_overshoot", overshoot: true},
		{name: "non_transactional_cleanup_wrap", cleanup: true},
		{name: "non_transactional_cleanup_wrap_pause_overshoot", cleanup: true, overshoot: true},
		{name: "transactional_execute_wrap", transactional: true},
		{name: "run_deadline_budget_cut", transactional: true, runDeadline: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := retryBudgetRecords(row.overshoot)
			if row.cleanup {
				for i := 1; i < len(records)-1; i++ {
					records[i]["reason"] = `drop the INVALID index "public"."things_kind" of this migration's own name, left by a build that failed or is still running: ` + records[i]["reason"].(string)
				}
				last := records[len(records)-2]
				records[len(records)-1]["error"] = fmt.Sprintf("apply migration 1: after %d attempts: %s", last["attempt"], last["reason"])
			}
			if row.transactional {
				for i := range len(records) - 1 {
					records[i]["reason"] = "execute migration: " + records[i]["reason"].(string)
				}
				if row.runDeadline {
					cutReason := "execute migration: " + (&pgmigrate.LockTimeoutError{
						Migration: name, Timeout: pgmigrate.LockTimeout, RunDeadline: true, RetryBudget: pgmigrate.LockTimeoutRetryBudget,
						Err: &pgconn.PgError{Code: "57014", Message: "canceling statement due to user request"},
					}).Error()
					last := records[len(records)-2]
					last["reason"] = cutReason
					last["spent"] = pgmigrate.LockTimeoutRetryBudget
				}
				last := records[len(records)-2]
				records[len(records)-1]["error"] = fmt.Sprintf("apply migration 1: after %d attempts: %s", last["attempt"], last["reason"])
			}
			child := childFromRetryRecords(t, records)
			if !child.exhaustedAttempts(name) {
				t.Fatalf("the production-budget refusal was not recognized: %+v", child)
			}
			distinct := child.migrationAttempts(name)
			want := len(child.Attempts)
			if row.overshoot {
				want--
			}
			if len(distinct) != want || len(distinct) < 3 {
				t.Fatalf("%d distinct attempts, want %d: %+v", len(distinct), want, distinct)
			}
			for i, attempt := range distinct {
				if attempt.Attempt != i+1 || !attempt.BudgetValid || attempt.Budget != pgmigrate.LockTimeoutRetryBudget {
					t.Errorf("distinct attempt %d has incomplete evidence: %+v", i+1, attempt)
				}
			}
		})
	}
	records := retryBudgetRecords(false)
	first := maps.Clone(records[0])
	first["msg"], first["spent"] = retryBudgetMessage, pgmigrate.LockTimeoutRetryBudget
	repeated := childFromRetryRecords(t, []map[string]any{first, first, first, {
		"msg": applyFailed, "error": fmt.Sprintf("after 1 attempt: %s", first["reason"]),
	}})
	if len(repeated.migrationAttempts(name)) != 1 || repeated.exhaustedAttempts(name) {
		t.Fatalf("repeated terminal lines manufactured distinct attempts: %+v", repeated)
	}
	twoAndRepeat := childFromRetryRecords(t, []map[string]any{
		records[0], records[1],
		func() map[string]any {
			over := maps.Clone(records[1])
			over["msg"], over["spent"] = retryOvershootMessage, pgmigrate.LockTimeoutRetryBudget+time.Second
			delete(over, "pause")
			return over
		}(),
		{"msg": applyFailed, "error": fmt.Sprintf("after 2 attempts: %s", records[1]["reason"])},
	})
	if len(twoAndRepeat.migrationAttempts(name)) != 2 || twoAndRepeat.exhaustedAttempts(name) {
		t.Fatalf("two distinct attempts plus a repeated overshoot line proved three attempts: %+v", twoAndRepeat)
	}
}

func TestRetryBudgetExhaustionRejectsCancellation(t *testing.T) {
	t.Parallel()
	const name = "20261207150000_things_kind.up.sql"
	records := retryBudgetRecords(false)
	cancelled := childFromRetryRecords(t, append(records[:3:3], map[string]any{
		"msg": applyFailed, "error": fmt.Sprintf("after 3 attempts: %s", records[2]["reason"]),
	}))
	if len(cancelled.migrationAttempts(name)) != 3 || cancelled.Attempts[2].Spent >= pgmigrate.LockTimeoutRetryBudget {
		t.Fatalf("the cancellation control does not have three attempts with budget remaining: %+v", cancelled)
	}
	if cancelled.exhaustedAttempts(name) {
		t.Fatal("a cancelled pause with its last SQLSTATE 55P03 error proved exhaustion")
	}
	for _, why := range []string{"context canceled", "context deadline exceeded", "observer failed"} {
		child := childFromRetryRecords(t, retryBudgetRecords(false))
		child.Interrupted = why
		if child.exhaustedAttempts(name) {
			t.Errorf("%s proved exhaustion", why)
		}
	}
	exhausted := childFromRetryRecords(t, records)
	if !exhausted.exhaustedAttempts(name) {
		t.Fatal("the completion-failure control did not start from genuine qualifying exhaustion")
	}
	for _, reason := range []string{"context canceled", "unexpected EOF", "invalid completion census acknowledgment: 2"} {
		failedRecords := append(slices.Clone(records[:len(records)-1]),
			map[string]any{"msg": "dispatch-migration-locks: the completion census failed", "error": reason},
			records[len(records)-1])
		child := childFromRetryRecords(t, failedRecords)
		if child.Error != exhausted.Error {
			t.Errorf("completion failure replaced the original migration error: %q, want %q", child.Error, exhausted.Error)
		}
		if child.exhaustedAttempts(name) {
			t.Errorf("a completion failure after genuine migration exhaustion proved the retry: %s", reason)
		}
	}
	child := childFromRetryRecords(t, retryBudgetRecords(false))
	child.Exit = -1
	if child.exhaustedAttempts(name) {
		t.Fatal("watchdog signal termination proved exhaustion")
	}
	for _, budget := range []time.Duration{proofMinBudget, pgmigrate.LockTimeoutRetryBudget} {
		if patience := holderPatience(nil, pgmigrate.LockTimeout, runOptions{RetryBudget: budget}); patience <= budget+pgmigrate.LockTimeout {
			t.Errorf("holderPatience = %s, must exceed the retry budget %s and one attempt more", patience, budget)
		}
	}
}

func TestRetryBudgetExhaustionMatchesTheTerminalFailure(t *testing.T) {
	t.Parallel()
	const name = "20261207150000_things_kind.up.sql"
	for _, change := range []string{"target", "final_error", "repeated_failure", "not_a_lock_failure"} {
		t.Run(change, func(t *testing.T) {
			records := retryBudgetRecords(change == "repeated_failure")
			last := records[len(records)-2]
			switch change {
			case "target":
				last["migration"] = "another.up.sql"
			case "final_error":
				records[len(records)-1]["error"] = "after 18 attempts: another migration failed with SQLSTATE 55P03"
			case "repeated_failure":
				last["reason"] = strings.ReplaceAll(last["reason"].(string), "things_kind", "another")
				records[len(records)-1]["error"] = fmt.Sprintf("after %d attempts: %s", last["attempt"], last["reason"])
			case "not_a_lock_failure":
				for _, record := range records[:len(records)-1] {
					record["reason"] = "migration " + name + " gave up waiting for a lock: context canceled"
				}
				records[len(records)-1]["error"] = fmt.Sprintf("after %d attempts: %s", last["attempt"], last["reason"])
			}
			if child := childFromRetryRecords(t, records); child.exhaustedAttempts(name) {
				t.Fatalf("mismatched %s proved exhaustion: %+v", change, child)
			}
		})
	}
}

func TestRetryBudgetExhaustionRequiresValidBudgetEvidence(t *testing.T) {
	t.Parallel()
	const name = "20261207150000_things_kind.up.sql"
	for _, change := range []string{
		"missing_spent", "missing_budget", "invalid_spent", "invalid_budget", "negative_spent",
		"short_budget", "backwards_spent", "budget_remaining", "nonterminal_over_budget",
		"missing_terminal", "invalid_timeout", "overshoot_with_budget_remaining",
	} {
		t.Run(change, func(t *testing.T) {
			records := retryBudgetRecords(change == "overshoot_with_budget_remaining")
			last := records[len(records)-2]
			switch change {
			case "missing_spent":
				delete(last, "spent")
			case "missing_budget":
				delete(last, "budget")
			case "invalid_spent":
				last["spent"] = "not a duration"
			case "invalid_budget":
				last["budget"] = "not a duration"
			case "negative_spent":
				last["spent"] = -time.Second
			case "short_budget":
				for _, record := range records[:len(records)-1] {
					record["budget"] = time.Second
				}
			case "backwards_spent":
				last["spent"] = time.Second
			case "budget_remaining":
				last["spent"] = pgmigrate.LockTimeoutRetryBudget - pgmigrate.LockTimeoutRetryPauseMax - time.Millisecond
			case "nonterminal_over_budget":
				records[0]["spent"] = pgmigrate.LockTimeoutRetryBudget
			case "missing_terminal":
				last["msg"] = retryPauseMessage
			case "invalid_timeout":
				last["lock_timeout"] = "invalid"
			case "overshoot_with_budget_remaining":
				last["spent"] = pgmigrate.LockTimeoutRetryBudget - time.Millisecond
			}
			child := childFromRetryRecords(t, records)
			if child.exhaustedAttempts(name) {
				t.Fatalf("invalid %s evidence proved exhaustion: %+v", change, child)
			}
			if (change == "invalid_spent" || change == "invalid_budget") &&
				(len(child.Attempts) != len(records)-1 || child.Attempts[len(child.Attempts)-1].BudgetValid) {
				t.Errorf("%s dropped or validated the malformed attempt line: %+v", change, child.Attempts)
			}
		})
	}
}
