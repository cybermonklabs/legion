package main

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// judgeAdded judges the one forward migration head adds, as the check does: on the base's schema
// built from empty, with the newest release's reach, through every run. It answers the judgement,
// the checker and the progressing schema's database, which holds the migration once it passed.
func judgeAdded(t *testing.T, head map[string]string) (migrationResult, *checker, string, pgmigrate.Migration) {
	t.Helper()
	return judgeAddedWithSetup(t, head, "")
}

// judgeAddedWithSetup runs setupSQL on the built template before any judged run copies it.
func judgeAddedWithSetup(t *testing.T, head map[string]string, setupSQL string) (migrationResult, *checker, string, pgmigrate.Migration) {
	t.Helper()
	ctx := testwait.Context(t)
	r, _ := releaseFixture(t, head)
	ch, err := readChange(ctx, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Added) != 1 {
		t.Fatalf("the fixture adds %d migrations, want 1", len(ch.Added))
	}
	var out bytes.Buffer
	c := testChecker(t, r.dir, &out)
	release, _, err := resolveRelease(ctx, ch.Root)
	if err != nil {
		t.Fatal(err)
	}
	if c.release, err = readReleaseSource(ctx, ch.Root, release); err != nil {
		t.Fatal(err)
	}
	set, migrations, err := readBaseSet(ctx, ch.Root, ch.Base)
	if err != nil {
		t.Fatal(err)
	}
	template, err := c.buildBase(ctx, ch.Base, set, migrations)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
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
	added := ch.Added[0]
	progress := maps.Clone(set)
	progress["migrations/"+added.Name] = &fstest.MapFile{Data: []byte(added.SQL)}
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

// The runner's bounded retry: a session holds a lock through all three of a fresh child's
// attempts, each of which times out, so the child exits non-zero having recorded no row; once the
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
//   - concurrent_index_drop: a writer on messages, a table every page reads, blocks all three
//     attempts under the failed child's one-second bound in the concurrent-drop phase. The fresh
//     child drops the index, records the version in one transaction and passes every safety rule.
//
// Every safety run keeps production's settings: no child sets an index build bound but the proof's
// failed child, and that only where a row names one (a concurrent-index proof, one second).
func TestTheRunnerTriesThreeTimesUnderAHolderThenAFreshRunCompletes(t *testing.T) {
	// Not parallel: each row's runs hold locks and wait out the runner's real bounds and pauses.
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
			phase:             "concurrent-drop",
			bound:             proofIndexBuildTimeout,
			logged:            fmt.Sprintf("%dms", proofIndexBuildTimeout.Milliseconds()),
			indexBuildTimeout: proofIndexBuildTimeout,
			dropped:           "messages_body",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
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
			if retry == nil || retry.Attempts != pgmigrate.LockTimeoutAttempts || retry.Exit == 0 || !slices.Equal(retry.Phases, []string{row.phase}) {
				t.Fatalf("the first child's retry evidence is %+v; want %d attempts, each timed out in its %s phase, and a non-zero exit", retry, pgmigrate.LockTimeoutAttempts, row.phase)
			}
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
	// Not parallel: the proof holds its blocker through all three attempts and their pauses.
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
	if retry == nil || retry.Relation != "things" || retry.Attempts != 3 || retry.Exit == 0 ||
		!slices.Equal(retry.Phases, []string{phaseSQL}) {
		t.Fatalf("the first child's retry evidence is %+v; want three timed-out migration-SQL attempts blocked on things and a non-zero exit", retry)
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
