package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// judgeAddedWithSetup runs setupSQL on a private template before any judged run copies it.
func judgeAddedWithSetup(t *testing.T, head map[string]string, setupSQL string) (migrationResult, *checker, string, pgmigrate.Migration) {
	t.Helper()
	ctx := testwait.Context(t)
	shared := sharedReleaseFixtureBase(t)
	progress := maps.Clone(shared.baseSet)
	for path, sql := range head {
		name, ok := strings.CutPrefix(path, migrationsDir+"/")
		if !ok || sql == "" || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		key := "migrations/" + name
		if _, base := shared.baseSet[key]; !base {
			progress[key] = &fstest.MapFile{Data: []byte(sql)}
		}
	}
	migrations, err := pgmigrate.Load(progress, "migrations")
	if err != nil {
		t.Fatalf("load the fixture's forward migrations: %v", err)
	}
	var added pgmigrate.Migration
	count := 0
	for _, m := range migrations {
		if _, base := shared.baseSet["migrations/"+m.Name]; !base {
			added = m
			count++
		}
	}
	if count != 1 {
		t.Fatalf("the fixture adds %d migrations, want 1", count)
	}
	var out bytes.Buffer
	c := &checker{applyBinary: applyBinary(t), runnerTimeout: pgmigrate.LockTimeout,
		out: &out, list: shared.list, server: shared.server, release: shared.release, scratch: t.TempDir()}
	template := shared.server.nextName("t")
	if err := shared.server.create(ctx, template, shared.template); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := shared.server.drop(context.WithoutCancel(ctx), template); err != nil {
			t.Errorf("drop the test's template: %v", err)
		}
	})
	if setupSQL != "" {
		conn, err := c.server.connect(ctx, template)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, setupSQL)
		conn.Close(ctx)
		if err != nil {
			t.Fatalf("prepare the judged template: %v", err)
		}
	}
	dir, err := writeSet(c.scratch, "set-1", progress)
	if err != nil {
		t.Fatal(err)
	}
	result := c.judgeMigration(ctx, &target{Migration: added, Set: dir, Template: template})
	var report bytes.Buffer
	result.Report.write(&report)
	t.Logf("check output:\n%s\nreport:\n%s", out.String(), report.String())
	return result, c, template, added
}

// The runner's bounded retry: a session holds a lock through at least three distinct attempts and
// every further attempt the shared production budget permits, until its own terminal refusal,
// so the child exits non-zero having recorded no row; once the
// session is released, a fresh child on that same failed-attempt database, neither copied nor
// reset, runs the migration's SQL, commits it and records exactly one complete row. Each row names
// the phase the attempts timed out in and its effective bound, apart from the lock_timeout the
// runner's log names:
//
//   - transactional_first_lock: where release traffic blocks none of a transactional migration's
//     statements, an ACCESS EXCLUSIVE holder on a table the runner first-locks blocks its SHARE
//     UPDATE EXCLUSIVE first lock, under FirstLockTimeout, before the runner sends the migration's
//     SQL. The migration declares a replaces identity, which its row records.
//   - alter_index_rename_statement: a session holding the index's pg_class row FOR UPDATE blocks
//     the rename statement itself, after the first lock on its table was granted, under the
//     migration's own 500 ms, while the runner's log names its own 5 s.
//   - concurrent_index_build: the release's writer, held through every attempt of a child whose
//     index build bound alone is one second (the proof's per-invocation option), keeps the
//     concurrent build waiting, so each attempt times out in its index-build phase; the fresh
//     child, under production's bound, drops any INVALID leftover and builds the index, which the
//     index audit reads finished once, and checkApplied finds one complete row and no index left
//     INVALID.
//   - concurrent_index_drop: a writer on messages, a table every page reads, blocks every
//     budget-permitted attempt under the failed child's one-second bound in the concurrent-drop phase. The fresh
//     child drops the index, records the version in one transaction and passes every safety rule.
//
// Every safety run keeps production's settings: no child sets an index build bound but the proof's
// failed child, and that only where a row names one (a concurrent-index proof, one second).
func TestTheRunnerExhaustsItsRetryBudgetUnderAHolderThenAFreshRunCompletes(t *testing.T) {
	t.Parallel()
	replaced := pgmigrate.Identity{Name: "20261207130000_things_vacuum.up.sql", Checksum: strings.Repeat("a", 64)}
	for _, row := range []struct {
		name, file, sql string
		setupSQL        string
		// proof is the label of the run that proves the retry, and holder its holder.
		proof, holder string
		phase         string
		bound         time.Duration
		logged        string
		// indexBuildTimeout is the proof's failed child's index build bound, zero for production's.
		indexBuildTimeout time.Duration
		// sqlLock is a lock of the migration's own SQL on the held relation, which the fresh
		// child's commit holds and no failed attempt's ever did; empty where the first lock's
		// mode is the SQL's too.
		sqlLock  string
		recorded pgmigrate.Identity
		// index is the index a concurrent build makes: one build of it finishes, the fresh child's.
		index string
		// dropped is the index a concurrent drop removes instead of building one.
		dropped string
	}{
		{
			name:     "transactional_first_lock",
			file:     replaced.Name,
			sql:      "-- replaces: " + replaced.String() + "\nset local lock_timeout = '500ms';\nalter table things set (autovacuum_enabled = false);\n",
			proof:    "lock proof things",
			holder:   holdAccessExclusive,
			phase:    phaseFirstLock,
			bound:    pgmigrate.FirstLockTimeout,
			logged:   fmt.Sprintf("%dms", pgmigrate.FirstLockTimeout.Milliseconds()),
			recorded: replaced,
		},
		{
			name:    "alter_index_rename_statement",
			file:    "20261207140000_things_key.up.sql",
			sql:     "set local lock_timeout = '500ms';\nalter index things_pkey rename to things_key;\n",
			proof:   "lock proof things_pkey",
			holder:  holdCatalogRow,
			phase:   phaseSQL,
			bound:   500 * time.Millisecond,
			logged:  fmt.Sprintf("%dms", pgmigrate.LockTimeout.Milliseconds()),
			sqlLock: "ShareUpdateExclusiveLock",
		},
		{
			name:              "concurrent_index_build",
			file:              "20261207150000_things_kind.up.sql",
			sql:               "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);\n",
			proof:             "retry proof things",
			holder:            holdWrite,
			phase:             phaseIndexBuild,
			bound:             proofIndexBuildTimeout,
			logged:            fmt.Sprintf("%dms", proofIndexBuildTimeout.Milliseconds()),
			indexBuildTimeout: proofIndexBuildTimeout,
			index:             "things_kind",
		},
		{
			name: "concurrent_index_drop",
			file: "20261207160000_drop_messages_body.up.sql",
			sql:  "-- pgmigrate:non-transactional\ndrop index concurrently if exists messages_body;\n",
			// run drops its database before returning, so record the index's absence in that
			// database at the version commit, with the same backend and transaction as its audit.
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
			proof:             "retry proof messages",
			holder:            holdWrite,
			phase:             phaseConcurrentDrop,
			bound:             proofIndexBuildTimeout,
			logged:            fmt.Sprintf("%dms", proofIndexBuildTimeout.Milliseconds()),
			indexBuildTimeout: proofIndexBuildTimeout,
			dropped:           "messages_body",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			result, c, template, added := judgeAddedWithSetup(t, files(migration(row.file), row.sql), row.setupSQL)
			if row.dropped != "" {
				for _, v := range result.Report.verdicts() {
					if !v.Verdict.passed() {
						t.Errorf("the concurrent drop's %s verdict did not pass: %+v", v.Rule, *v.Verdict)
					}
				}
			}
			if len(result.Report.Failures) > 0 {
				t.Fatalf("the migration's runs failed: %v", result.Report.Failures)
			}
			var proof *runResult
			for i, run := range result.Runs {
				if run.Options.label() == row.proof {
					proof = &result.Runs[i]
				}
				for j, child := range run.Children {
					want := time.Duration(0)
					if run.Options.label() == row.proof && j == 0 {
						want = row.indexBuildTimeout
					}
					if child.IndexBuildTimeout != want {
						t.Errorf("run %s's child %s set the index build bound %s, want %s: every safety run keeps production's", run.Options.label(), child.Label, child.IndexBuildTimeout, want)
					}
				}
			}
			if proof == nil {
				t.Fatalf("no run %q proved the retry", row.proof)
			}
			if !slices.Equal(proof.Options.Holders, []string{row.holder}) || len(proof.Failures) > 0 || !proof.Retried {
				t.Fatalf("the proof held %v, failed %v, retried %t; want the %s holder, no failure and a retry", proof.Options.Holders, proof.Failures, proof.Retried, row.holder)
			}
			retry := proof.Retry
			if retry == nil || retry.Attempts < 3 || !retry.Exhausted || retry.Exit == 0 || !slices.Equal(retry.Phases, []string{row.phase}) {
				t.Fatalf("the first child's retry evidence is %+v; want at least three distinct attempts through genuine production-budget refusal in its %s phase and a non-zero exit", retry, row.phase)
			}
			if retry.Elapsed <= 0 || len(retry.Distinct) != retry.Attempts || retry.Terminal.Budget != pgmigrate.LockTimeoutRetryBudget {
				t.Errorf("retry evidence lacks elapsed wall time, distinct numbered attempts or the production budget: %+v", retry)
			}
			t.Logf("bounded retry %s elapsed wall time: %s; terminal spent=%s budget=%s reason=%s",
				row.name, retry.Elapsed, retry.Terminal.Spent, retry.Terminal.Budget, retry.Terminal.Message)
			if !slices.ContainsFunc(retry.Bounds, func(b phaseBound) bool { return b.Phase == row.phase && b.Known && b.Bound == row.bound }) {
				t.Errorf("the attempts' effective bounds are %v, want %s in the %s phase", retry.Bounds, row.bound, row.phase)
			}
			for _, logged := range retry.RunnerLogged {
				if logged != row.logged {
					t.Errorf("the runner's log names lock_timeout %v for the attempts, want %s each, kept apart from the effective bound", retry.RunnerLogged, row.logged)
					break
				}
			}
			if len(proof.Children) != 2 || proof.Children[1].Exit != 0 {
				t.Fatalf("the proof's children %+v; want the failed child, then a fresh child that completed", proof.Children)
			}
			if proof.Children[0].Application == proof.Children[1].Application {
				t.Errorf("the failed child and the fresh child ran as one application, %s; want a fresh process", proof.Children[0].Application)
			}
			commits := slices.DeleteFunc(slices.Clone(proof.Audit), func(a auditRow) bool { return a.Version != int64(added.Version) })
			if len(commits) == 0 {
				t.Fatalf("the proof's commit audit read no transaction that recorded version %d", added.Version)
			}
			if commits[0].PID == 0 || slices.ContainsFunc(commits, func(a auditRow) bool { return a.Transaction != commits[0].Transaction }) {
				t.Errorf("the version was recorded by %d transactions, want the fresh child's one: %+v", len(commits), commits)
			}
			if row.sqlLock != "" && !slices.ContainsFunc(commits, func(a auditRow) bool {
				return a.Relation == proof.Options.Relation.OID && a.Mode == row.sqlLock && a.Granted
			}) {
				t.Errorf("the fresh child's commit holds no %s on %s, the migration's own statement's: %+v", row.sqlLock, proof.Options.Relation.Name, commits)
			}
			if row.dropped != "" {
				drops := slices.DeleteFunc(slices.Clone(proof.Audit), func(a auditRow) bool {
					return a.LockType != "index absent" && a.LockType != "index present"
				})
				if len(drops) != 1 || drops[0].LockType != "index absent" || drops[0].Object != row.dropped ||
					drops[0].PID != commits[0].PID || drops[0].Transaction != commits[0].Transaction {
					t.Errorf("the proof's index-drop audit read %+v; want %s absent in the fresh child's version transaction %+v", drops, row.dropped, commits[0])
				}
				if builds := slices.DeleteFunc(slices.Clone(proof.Audit), func(a auditRow) bool { return a.LockType != "index target" }); len(builds) != 0 {
					t.Errorf("the concurrent drop finished index builds %+v; want none", builds)
				}
			} else if row.index != "" {
				builds := slices.DeleteFunc(slices.Clone(proof.Audit), func(a auditRow) bool { return a.LockType != "index target" })
				if len(builds) != 1 || builds[0].Object != row.index || builds[0].Relation != proof.Options.Relation.OID || builds[0].PID == 0 {
					t.Errorf("the proof's index audit read the finished builds %+v; want one, of %s on %s, the fresh child's", builds, row.index, proof.Options.Relation.Name)
				}
			}

			if row.recorded == (pgmigrate.Identity{}) {
				return
			}
			conn, err := c.server.connect(ctx, template)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			var name, checksum, applied string
			if err := conn.QueryRow(ctx, "select name, checksum, applied_checksum from "+versionTable+" where version = $1", added.Version).Scan(&name, &checksum, &applied); err != nil {
				t.Fatal(err)
			}
			if name != row.recorded.Name || checksum != row.recorded.Checksum || applied != added.Checksum {
				t.Errorf("the version row records %s sha256:%s, applied sha256:%s; want the replaced identity %s, applied the file's own sha256:%s", name, checksum, applied, row.recorded, added.Checksum)
			}
		})
	}
}

func TestRetryProofHoldsUpdatedTableNotForeignKeyNeighbors(t *testing.T) {
	t.Parallel()
	setupSQL := `
		alter table things add column person_email text references people (email);
		create table alpha_child (thing_id bigint references things (id));
		insert into people (email) values ('owner@example.invalid');
		insert into things (kind, person_email) values ('empty', 'owner@example.invalid');
		insert into alpha_child (thing_id) select id from things;
	`
	result, _, _, added := judgeAddedWithSetup(t, files(
		migration("20261207170000_fill_things.up.sql"),
		"set local lock_timeout = '500ms'; update things set kind = 'filled';\n",
	), setupSQL)

	people := slices.IndexFunc(result.Selection.Kept, func(k keptRelation) bool { return k.Info.Name == "people" })
	things := slices.IndexFunc(result.Selection.Kept, func(k keptRelation) bool { return k.Info.Name == "things" })
	if people < 0 || things <= people {
		t.Fatalf("the kept relations are %+v; want people before things so the earlier foreign-key neighbor can expose a wrong blocker", result.Selection.Kept)
	}
	for _, name := range []string{"people", "things"} {
		if !slices.ContainsFunc(result.Selection.Touched, func(r relationInfo) bool { return r.Name == name }) {
			t.Errorf("the touched relations are %+v; want %s included", result.Selection.Touched, name)
		}
	}
	if !result.Report.passed() || !result.Applied || len(result.Report.Failures) != 0 {
		t.Fatalf("the non-key update passed=%t, applied=%t, failures=%v; want all five verdicts to pass, an applied migration and no failures",
			result.Report.passed(), result.Applied, result.Report.Failures)
	}

	var proof *runResult
	proofs := 0
	for i := range result.Runs {
		if result.Runs[i].Options.ExpectRetries {
			proofs++
			proof = &result.Runs[i]
		}
	}
	if proofs != 1 {
		t.Fatalf("the migration ran %d ExpectRetries proofs, want exactly one", proofs)
	}
	if proof.Options.Relation.Name != "things" || !slices.Equal(proof.Options.Holders, []string{holdAccessExclusive}) {
		t.Fatalf("the retry proof held %v on %s; want ACCESS EXCLUSIVE on things, not people or alpha_child",
			proof.Options.Holders, proof.Options.Relation.Name)
	}
	if len(proof.Failures) != 0 || !proof.Retried || proof.Database == "" {
		t.Fatalf("the proof on database %q failed %v, retried %t; want failed attempts followed by a commit on that same database",
			proof.Database, proof.Failures, proof.Retried)
	}
	retry := proof.Retry
	if retry == nil || retry.Relation != "things" || retry.Attempts < 3 || !retry.Exhausted || retry.Exit == 0 ||
		!slices.Equal(retry.Phases, []string{phaseSQL}) {
		t.Fatalf("the first child's retry evidence is %+v; want distinct migration-SQL attempts through genuine production-budget refusal blocked on things and a non-zero exit", retry)
	}
	if len(retry.Bounds) == 0 || slices.ContainsFunc(retry.Bounds, func(b phaseBound) bool {
		return b.Phase != phaseSQL || !b.Known || b.Bound != 500*time.Millisecond
	}) {
		t.Errorf("the attempts' effective bounds are %v; want the migration's 500ms in its SQL phase", retry.Bounds)
	}
	if len(proof.Children) != 2 || proof.Children[0].Exit == 0 || proof.Children[1].Exit != 0 ||
		proof.Children[0].Application == "" || proof.Children[1].Application == "" ||
		proof.Children[0].Application == proof.Children[1].Application {
		t.Fatalf("the proof's children are %+v; want a failed child followed by a fresh process that completed", proof.Children)
	}

	// The proof's audit is read on its failed-attempt database after the fresh child's restart.
	commit := slices.IndexFunc(proof.Audit, func(a auditRow) bool {
		return a.Version == int64(added.Version) && a.Relation == proof.Options.Relation.OID &&
			a.Mode == "RowExclusiveLock" && a.Granted
	})
	if commit < 0 {
		t.Fatalf("the proof's commit audit has no version %d recorded while holding the update's ROW EXCLUSIVE on things: %+v", added.Version, proof.Audit)
	}
	recorded := proof.Audit[commit]
	if recorded.PID == 0 || recorded.Transaction == "" || slices.ContainsFunc(proof.Audit, func(a auditRow) bool {
		return a.Version == int64(added.Version) && (a.PID != recorded.PID || a.Transaction != recorded.Transaction)
	}) {
		t.Errorf("the proof's version %d was not recorded by one fresh-child transaction: %+v", added.Version, proof.Audit)
	}
}

// retryBudgetRecords models production's logged duration fields, not a runtime clock or budget
// override. The overshoot case repeats the last actual attempt after a late pause.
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
	attempts, final := readChildLog(output.String())
	return childRun{Exit: 1, Attempts: attempts, Error: final, Output: output.String()}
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
	child := childFromRetryRecords(t, retryBudgetRecords(false))
	child.Exit = -1
	if child.exhaustedAttempts(name) {
		t.Fatal("watchdog signal termination proved exhaustion")
	}
	if patience := holderPatience(nil, "things", pgmigrate.LockTimeout, proofIndexBuildTimeout); patience <= pgmigrate.LockTimeoutRetryBudget {
		t.Errorf("holderPatience = %s, must exceed production retry budget %s", patience, pgmigrate.LockTimeoutRetryBudget)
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
