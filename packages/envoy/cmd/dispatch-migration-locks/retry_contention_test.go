package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestRetryProofRequiresObservedHolderContention(t *testing.T) {
	const sql = `set local lock_timeout='500ms';
	do $$ begin
		if exists (select from pg_catalog.pg_lock_status() l
			where l.relation::oid='public.things'::regclass::oid and l.granted and l.mode::text='AccessExclusiveLock'
			and l.database::oid=(select oid from pg_catalog.pg_database where datname=current_database())) then
			perform pg_sleep(0.1);
			raise sqlstate '55P03';
		end if;
	end $$;
	update things set kind='filled';`
	judging := startAdded(t, "20261226120000_retry_contention.up.sql", sql, "")
	t.Parallel()
	result, _, _, _ := judging.finish(t)
	var proof *runResult
	for i := range result.Runs {
		if result.Runs[i].Options.ExpectRetries {
			proof = &result.Runs[i]
		}
	}
	if proof == nil || len(proof.Children) == 0 || !proof.Children[0].exhaustedAttempts(judging.judging.target.Migration.Name) {
		t.Fatalf("missing genuine runner exhaustion: %+v", proof)
	}
	if proof.Retried || result.Report.passed() || !strings.Contains(strings.Join(proof.Failures, "; "), "holder-induced contention") {
		t.Fatalf("SQL-raised timeout proved holder contention: %+v", proof)
	}
}

func TestTrustedObserverAndCatalogIgnoreDatabaseSearchPath(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "trusted_observer", set500+"lock table things in share mode; select pg_sleep(0.2);", `
		create schema masking;
		create view masking.pg_locks as select * from pg_catalog.pg_locks where mode<>'ShareLock';
		create view masking.pg_class as select * from pg_catalog.pg_class where relname<>'things';`)
	ctx := judgingContext(t)
	execOn(t, c, target.Template, "alter database "+pgx.Identifier{target.Template}.Sanitize()+" set search_path=public,masking,pg_catalog;")
	raw, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close(context.WithoutCancel(ctx))
	var visible bool
	if err := raw.QueryRow(ctx, "select exists(select from pg_class where relname='things')").Scan(&visible); err != nil || visible {
		t.Fatalf("isolated database did not shadow the catalog: visible=%t error=%v", visible, err)
	}
	cat, err := readCatalog(ctx, raw)
	if err != nil || cat.byName["things"].OID != target.Catalog.byName["things"].OID {
		t.Fatalf("trusted catalog lost things: %+v error=%v", cat.byName["things"], err)
	}
	watched := c.watch(ctx, target, target.Template, "trusted observer", nil, nil, runOptions{})
	if watched.observe != nil || watched.child.Exit != 0 || !slices.ContainsFunc(watched.polls, func(sample observation) bool {
		return slices.ContainsFunc(sample.Locks, func(lock lockRow) bool {
			return lock.Relation == target.Catalog.byName["things"].OID && lock.Mode == "ShareLock" && lock.Granted
		})
	}) {
		t.Fatalf("trusted observer lost a masked SHARE: error=%v child=%+v polls=%+v", watched.observe, watched.child, watched.polls)
	}
}

func TestCommitAuditResolvesCatalogsBeforeFirstDeferredCall(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"public,pg_catalog", "public,masking,pg_catalog"} {
		t.Run(path, func(t *testing.T) {
			c, target := runtimeTarget(t, "trusted_audit", set500+"set local search_path="+path+"; lock table things in share mode;", `
				create schema masking;
				create view masking.pg_locks as select * from pg_catalog.pg_locks where mode<>'ShareLock';
				create view masking.pg_stat_activity as select * from pg_catalog.pg_stat_activity where false;
				create view masking.pg_database as select * from pg_catalog.pg_database where false;`)
			run := c.timedRun(judgingContext(t), target, runOptions{Kind: "unheld"})
			runtimeReport(t, target, run)
			if !holdsAt(versionCommit(t, &run, target.Migration), target.Catalog.byName["things"], "ShareLock") {
				t.Fatalf("deferred audit used migration search_path %s: %+v", path, run.Audit)
			}
		})
	}
}

func TestRetryContentionRequiresEveryAttemptAndExactHolder(t *testing.T) {
	t.Parallel()
	const name = "20261207150000_things_kind.up.sql"
	child := childFromRetryRecords(t, retryBudgetRecords(false))
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var waits []retryContention
	for i := range child.Attempts {
		child.Attempts[i].At = base.Add(time.Duration(i+1) * time.Second)
		waits = append(waits, retryContention{At: base.Add(time.Duration(i)*time.Second + time.Millisecond),
			End: base.Add(time.Duration(i)*time.Second + 2*time.Millisecond), PID: int32(70 + i),
			Transaction: "7/1", Holder: 80, Relation: 17000, LockType: "relation", Mode: "ShareLock"})
	}
	for _, row := range []struct {
		name string
		edit func([]retryContention) []retryContention
		want bool
	}{
		{"all_attempts", func(w []retryContention) []retryContention { return w }, true},
		{"missing_attempt", func(w []retryContention) []retryContention { return w[1:] }, false},
		{"another_holder", func(w []retryContention) []retryContention { w[0].Holder = 81; return w }, false},
		{"after_failure", func(w []retryContention) []retryContention {
			w[0].At, w[0].End = child.Attempts[0].At.Add(time.Millisecond), child.Attempts[0].At.Add(2*time.Millisecond)
			return w
		}, false},
		{"same_transaction", func(w []retryContention) []retryContention { w[1].PID = w[0].PID; return w }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := contentionAttempts(child.migrationAttempts(name), row.edit(slices.Clone(waits)), []uint32{80})
			if (len(got) == len(child.migrationAttempts(name))) != row.want {
				t.Fatalf("attributed %d of %d attempts: %+v", len(got), len(child.migrationAttempts(name)), got)
			}
		})
	}
}

func TestEarlierMigrationCannotMaskWholeChangeObserver(t *testing.T) {
	var out logtest.Buffer
	c := testChecker(t, &out)
	query := c.server.url.Query()
	query.Set("search_path", "public,masking,pg_catalog")
	c.server.url.RawQuery = query.Encode()
	const masked = "20261226121000_masking.up.sql"
	const held = "20261226121001_share_hold.up.sql"
	ch := fixtureChange(t, files(
		masked, set500+`create schema masking;
			create view masking.pg_locks as select * from pg_catalog.pg_lock_status() where mode<>'ShareLock';`,
		held, set500+`savepoint before_hold; lock table things in share mode; select pg_sleep(1); rollback to before_hold;`,
	))
	ctx, cancel := context.WithCancel(judgingContext(t))
	t.Cleanup(cancel)
	done := make(chan struct{})
	var passed bool
	var err error
	go func() {
		passed, err = c.judgeChange(ctx, ch)
		close(done)
		out.Notify()
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if t.Failed() {
			t.Logf("judging ended: passed %t, error %v\n%s", passed, err, out.String())
		}
	})
	awaitRetryProof(t, &out, "things", done)
	t.Parallel()
	<-done
	output := out.String()
	if err != nil || passed {
		t.Fatalf("masked whole change passed=%t error=%v:\n%s", passed, err, output)
	}
	for _, want := range []string{
		"verdict " + held + " one-table: pass",
		"verdict " + held + " every-page-list: pass",
		"verdict " + held + " read-probe: pass",
		"verdict " + held + " hold-timer: FAIL",
		"verdict " + held + " write-bound: FAIL",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("whole change lacks %q:\n%s", want, output)
		}
	}
	t.Logf("whole-change report:\n%s", output)
}

func TestMixedInsertUpdateTriggerGetsWholeJudgement(t *testing.T) {
	const setup = `create table source(id integer primary key, note text);
		create table incoming(id integer, note text);
		create table sink(note text);
		create function audit_fn() returns trigger language plpgsql as $$
			begin update sink set note='effect'; return new; end $$;
		create trigger mixed after insert or update of note on source
			for each row execute function audit_fn();`
	const sql = set500 + `insert into source(id,note) select id,note from incoming
		on conflict(id) do update set id=excluded.id;`
	a := startAdded(t, "20261226122000_mixed_trigger.up.sql", sql, setup)
	t.Parallel()
	result, c, _, _ := a.finish(t)
	want := []bool{false, true, true, true, true}
	if len(result.Report.Failures) != 0 {
		t.Fatal(result.Report.Failures)
	}
	for i, v := range result.Report.verdicts() {
		if v.Verdict.passed() != want[i] {
			t.Errorf("mixed trigger %s passed=%t want=%t: %+v", v.Rule, v.Verdict.passed(), want[i], v.Verdict)
		}
	}
	if !result.Selection.names()["sink"] {
		t.Fatalf("empty-source trigger sink got no sessions: %+v", result.Selection)
	}
	for _, row := range []struct {
		event      string
		writesSink bool
	}{
		{"insert", true},
		{"update of note", false},
	} {
		t.Run(row.event, func(t *testing.T) {
			ctx := judgingContext(t)
			conn, err := c.server.connect(ctx, a.judging.target.Template)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.WithoutCancel(ctx))
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if _, err := tx.Exec(ctx, "drop trigger mixed on source; create trigger mixed after "+row.event+" on source for each row execute function audit_fn()"); err != nil {
				t.Fatal(err)
			}
			statements, err := pgmigrate.StatementLocks(ctx, tx, sql, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			selection := selectRelations(statements, nil, a.judging.target.Catalog)
			j := judgement{Statements: statements, Kept: selection.names(), Catalog: a.judging.target.Catalog}
			if j.oneTable().passed() == row.writesSink {
				t.Errorf("%s one-table passed=%t, sink writes=%t: %+v", row.event, j.oneTable().passed(), row.writesSink, statements)
			}
		})
	}
}

func TestEventAuditsResolveCatalogsUnderCallerSearchPath(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "trusted_event_audit", "select 1;", `
		create schema masking;
		create view masking.pg_locks as select * from pg_catalog.pg_locks where false;
		create view masking.pg_index as select * from pg_catalog.pg_index where false;
		create view masking.pg_database as select * from pg_catalog.pg_database where false;
		create index removed_by_audit on things(kind);`)
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var removed uint32
	if err := conn.QueryRow(ctx, "select 'removed_by_audit'::regclass::oid").Scan(&removed); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, auditSQL(true, removed)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `set search_path=public,masking,pg_catalog;
		create index added_by_audit on things(kind);
		drop index removed_by_audit;`); err != nil {
		t.Fatal(err)
	}
	audit, err := readAudit(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(audit, func(row auditRow) bool {
		return row.LockType == "index target" && row.Object == "added_by_audit" &&
			row.Relation == target.Catalog.byName["things"].OID && row.PID != 0 && !clearedTransaction(row.Transaction)
	}) {
		t.Errorf("CREATE INDEX audit used caller catalogs: %+v", audit)
	}
	if !slices.ContainsFunc(audit, func(row auditRow) bool {
		return row.LockType == dropHoldAudit && row.Relation == removed && row.PID != 0 && row.Granted && row.Mode == "AccessExclusiveLock"
	}) {
		t.Errorf("DROP INDEX audit used caller catalogs: %+v", audit)
	}
}

func TestCatalogReadsKeepMigrationNameResolution(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "reader_search_path", set500+"update selected set note='filled';", `
		create schema chosen;
		create table chosen.selected(id integer, note text);
		create table public.selected(id integer, note text);
		create index chosen_key on chosen.selected(id);
		create schema masking;
		create view masking.pg_class as select * from pg_catalog.pg_class where relname<>'selected';
		create view masking.pg_index as select * from pg_catalog.pg_index where false;
		create view masking.pg_namespace as select * from pg_catalog.pg_namespace where nspname<>'chosen';`)
	ctx := judgingContext(t)
	execOn(t, c, target.Template, "alter database "+pgx.Identifier{target.Template}.Sanitize()+" set search_path=chosen,public,masking,pg_catalog;")
	if err := c.readTarget(ctx, target); err != nil {
		t.Fatal(err)
	}
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var oid uint32
	if err := conn.QueryRow(ctx, "select 'chosen.selected'::pg_catalog.regclass::pg_catalog.oid").Scan(&oid); err != nil {
		t.Fatal(err)
	}
	if target.Catalog.byName["selected"].OID != oid {
		t.Fatalf("catalog redirected migration names: selected=%+v want oid=%d", target.Catalog.byName["selected"], oid)
	}
	h, err := startHolders(ctx, c.server, target.Template, target.Catalog.byName["selected"], []string{holdRead})
	if err != nil {
		t.Fatal(err)
	}
	defer h.release()
	var held bool
	if err := conn.QueryRow(ctx, `select exists(select from pg_catalog.pg_locks
		where pid=$1 and relation=$2 and granted and mode='AccessShareLock')`, h.pids()[0], oid).Scan(&held); err != nil || !held {
		t.Fatalf("holder changed migration resolution: held=%t error=%v", held, err)
	}
	build, err := readPreservedBuild(ctx, conn, "create index concurrently if not exists chosen_key on selected(id)")
	if err != nil || build == nil || build.Table.OID != oid {
		t.Fatalf("preserved catalog redirected migration names: build=%+v error=%v", build, err)
	}
	if err := build.verify(ctx, conn); err != nil {
		t.Fatalf("unchanged selected index was not preserved under masked catalogs: %v", err)
	}
}

func TestRetryProofRefusesAnUnexecutedDependency(t *testing.T) {
	const file = "20261226123000_dependency.up.sql"
	for _, row := range []struct {
		name, body string
		executed   bool
	}{
		{"unexecuted", "do $$ begin if false then perform id from a; end if; end $$;", false},
		{"remedy_deletes_branch", "", false},
		{"executed", "do $$ begin perform id from a; end $$;", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			judging := startAdded(t, file, set500+row.body+"create table made(id integer);", "create table a(id integer);")
			t.Parallel()
			result, _, _, _ := judging.finish(t)
			if row.name == "remedy_deletes_branch" {
				if !result.Report.passed() || len(result.Selection.Kept) != 0 ||
					slices.ContainsFunc(result.Runs, func(run runResult) bool { return run.Options.ExpectRetries }) {
					t.Fatalf("deleting the dead branch did not pass without an existing dependency: %+v", result)
				}
				return
			}
			if !result.Selection.names()["a"] {
				t.Fatal("possible dependency a lost its sessions")
			}
			if row.executed {
				if !result.Report.passed() {
					t.Fatalf("executed dependency did not pass: %+v", result.Report)
				}
				provenRetry(t, result, wantProof{relation: "a", kind: "r", holders: []string{holdAccessExclusive},
					phase: phaseSQL, bound: 500 * time.Millisecond, logged: milliseconds(5 * time.Second)})
				return
			}
			if result.Report.passed() || len(result.Report.Failures) == 0 {
				t.Fatalf("unexecuted dependency passed: %+v", result.Report)
			}
			for _, v := range result.Report.verdicts() {
				if v.Verdict.passed() {
					t.Errorf("unexecuted dependency %s verdict passed: %+v", v.Rule, *v.Verdict)
				}
			}
			failure := strings.Join(result.Report.Failures, "; ")
			for _, want := range []string{file, "on a", "no blocking request on a was established in this proof", "required retry proof cannot be made", "if the table is referenced only by a branch that never runs, delete that branch"} {
				if !strings.Contains(failure, want) {
					t.Errorf("unexecuted dependency refusal lacks %q: %s", want, failure)
				}
			}
		})
	}
	t.Parallel()
}
