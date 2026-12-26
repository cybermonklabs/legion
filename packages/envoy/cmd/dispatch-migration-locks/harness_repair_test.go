package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestObserverTracksBackendAcrossMigrationChanges(t *testing.T) {
	const file = "20261207235959_unlock_bypass.up.sql"
	const slow = "set local lock_timeout='500ms'; select pg_advisory_unlock_all(); savepoint s; lock table things in share mode; select pg_sleep(1); rollback to s; select pg_advisory_lock(8150001);"
	judging := startAdded(t, file, slow, "")
	t.Run("ordinary", func(t *testing.T) {
		c, target := runtimeTarget(t, "ordinary", set500+`select pg_advisory_unlock_all();
savepoint before_hold;
lock table things in share mode;
select pg_sleep(0.05);
rollback to before_hold;
select pg_advisory_lock(8150001);
`)
		ctx := judgingContext(t)
		for _, held := range []bool{true, false} {
			options := runOptions{Kind: "unheld", Relation: target.Catalog.byName["things"], Probes: true}
			if held {
				options.Kind, options.Holders, options.Policy = "holder", []string{holdRead, holdWrite}, releaseAfterAttempt
			}
			run := c.timedRun(ctx, target, options)
			r := runtimeReport(t, target, run)
			if !r.passed() {
				t.Errorf("%s ordinary short hold failed: %+v", options.Kind, r)
			}
			if len(run.Probes) == 0 || !slices.ContainsFunc(run.Transactions, func(tx observedTransaction) bool {
				return slices.ContainsFunc(tx.Locks, func(lock observedLock) bool {
					return lock.Relation == "things" && lock.Mode == "ShareLock" && lock.Granted
				})
			}) {
				t.Fatalf("%s lost migration coverage: transactions %+v, probes %+v", options.Kind, run.Transactions, run.Probes)
			}
		}
	})
	t.Parallel()
	result, _, _, _ := judging.finish(t)
	if result.Report.HoldTimer.passed() || result.Report.WriteBound.passed() || len(result.Report.Failures) != 0 {
		t.Fatalf("whole judge lost the released backend: hold=%t writer=%t failures=%v", result.Report.HoldTimer.passed(), result.Report.WriteBound.passed(), result.Report.Failures)
	}
	provenRetry(t, result, wantProof{relation: "things", kind: "r", holders: []string{holdRead, holdWrite}, phase: phaseSQL,
		bound: 500 * time.Millisecond, logged: milliseconds(pgmigrate.LockTimeout)})
	if !slices.ContainsFunc(result.Runs, func(run runResult) bool {
		return run.Options.Kind == "unheld" && len(run.Probes) != 0 &&
			slices.ContainsFunc(run.Transactions, func(tx observedTransaction) bool {
				return slices.ContainsFunc(tx.Locks, func(lock observedLock) bool {
					return lock.Relation == "things" && lock.Mode == "ShareLock" && lock.Granted && lock.Hold > time.Second/2
				})
			})
	}) {
		t.Fatalf("whole judge unheld run lost the long granted SHARE or its probes: %+v", result.Runs)
	}
}

func TestExplicitTimeoutRefusalStartsNoRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql, bound string }{
		{"set", "set local lock_timeout='2min'; alter table things add column refused text;", "2m0s"},
		{"overridden_set_config", "select pg_catalog.set_config('lock_timeout','20s',true); set local lock_timeout='500ms'; create table made(id int);", "20s"},
		{"unknown_request", "select pg_catalog.set_config('lock_timeout','500ms',true); alter table things add column refused text;", "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, target := runtimeTarget(t, row.name, row.sql)
			var out bytes.Buffer
			c.out = &out
			g := c.startJudging(judgingContext(t), target)
			c.runTables(judgingContext(t), g)
			result := g.finish()
			c.sayReport(result.Report)
			if result.Report.passed() || len(result.Report.Failures) != 1 || len(result.Runs) != 0 {
				t.Fatalf("refused migration: passed=%t failures=%v runs=%d; want one refusal and no discovery, holder or proof", result.Report.passed(), result.Report.Failures, len(result.Runs))
			}
			for _, v := range result.Report.verdicts() {
				if v.Verdict.passed() {
					t.Errorf("unexercised %s passed: %+v", v.Rule, *v.Verdict)
				}
			}
			for _, want := range []string{row.bound, "lock_timeout", "remedy: a lock_timeout of 10s or less", "verdict " + target.Migration.Name} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("published refusal does not name %q:\n%s", want, out.String())
				}
			}
		})
	}
}

func TestRetryBlockerPrefersExecutedDependencies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql, want string }{
		{"later_branch", `do $$ begin if false then perform id from a; end if; update z set note='x'; end $$;`, "z"},
		{"earlier_branch", `do $$ begin perform id from a; if false then update z set note='x'; end if; end $$;`, "a"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, target := runtimeTarget(t, row.name, set500+row.sql, "create table a(id int); create table z(id int,note text);")
			discovery := c.timedRun(judgingContext(t), target, runOptions{Kind: "discovery"})
			if len(discovery.Failures) != 0 {
				t.Fatal(discovery.Failures)
			}
			selection := selectRelations(target.Statements, observedRelations(discovery, target.Catalog), target.Catalog)
			if !selection.names()["a"] || !selection.names()["z"] {
				t.Fatalf("possible dependency coverage lost: %+v", selection)
			}
			proof, _, err := c.proofOptions(target, migrationResult{Selection: selection, Runs: []runResult{discovery}})
			if err != nil || proof == nil || proof.Relation.Name != row.want || !slices.Equal(proof.Holders, []string{holdAccessExclusive}) {
				t.Fatalf("proof=%+v, error=%v; want actual dependency %s", proof, err, row.want)
			}
		})
	}
}

func TestCommitAuditSurvivesReplicaMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"origin", "replica"} {
		t.Run(mode, func(t *testing.T) {
			c, target := runtimeTarget(t, "audit_"+mode, set500+"set local session_replication_role='"+mode+"'; update things set kind='changed';")
			run := c.timedRun(judgingContext(t), target, runOptions{Kind: "unheld"})
			runtimeReport(t, target, run)
			commit := versionCommit(t, &run, target.Migration)
			if !holdsAt(commit, target.Catalog.byName["things"], "RowExclusiveLock") {
				t.Errorf("%s commit audit lost the target update: %+v", mode, commit)
			}
		})
	}
}

func TestReaderProbeUsesOnlyConflictingRequestBounds(t *testing.T) {
	t.Parallel()
	statements := []pgmigrate.StatementLock{
		statementOf("select id from things", "things", "AccessShareLock", 5*time.Second),
		statementOf("lock table things in access exclusive mode", "things", "AccessExclusiveLock", 100*time.Millisecond),
	}
	if got := readerProbeTimeout(statements, "things", 5*time.Second); got != 1600*time.Millisecond {
		t.Errorf("reader timeout=%s, want 1.6s for the only request that conflicts with reads", got)
	}
	at := time.Now()
	child := childRun{Attempts: []childAttempt{
		{At: at.Add(time.Second), Key: "migration", Name: "bounds.up.sql", Attempt: 1, Phase: phaseSQL, LockTimeout: "5000ms"},
		{At: at.Add(2 * time.Second), Key: "migration", Name: "bounds.up.sql", Attempt: 2, Phase: phaseSQL, LockTimeout: "5000ms"},
	}}
	relation := relationInfo{OID: 17000, Name: "things", Schema: "public", Relname: "things", Kind: "r"}
	target := &target{Migration: pgmigrate.Migration{Name: "bounds.up.sql"}, Statements: statements,
		Catalog: catalog{byOID: map[uint32]relationInfo{relation.OID: relation}, byName: map[string]relationInfo{relation.Name: relation}}}
	proof := runOptions{Relation: relation, Holders: []string{holdRead}}
	waits := []retryContention{
		{At: at.Add(time.Millisecond), End: at.Add(2 * time.Millisecond), PID: 70, Transaction: "7/1", Holder: 80, Relation: relation.OID, LockType: "relation", Mode: "AccessExclusiveLock"},
		{At: at.Add(time.Second + time.Millisecond), End: at.Add(time.Second + 2*time.Millisecond), PID: 71, Transaction: "7/2", Holder: 80, Relation: relation.OID, LockType: "relation", Mode: "AccessExclusiveLock"},
	}
	retry := readRetry(target, proof, child)
	retry.attachContention(target, waits, []uint32{80})
	if len(retry.Bounds) != 2 || slices.ContainsFunc(retry.Bounds, func(b phaseBound) bool { return !b.Known || b.Bound != 100*time.Millisecond }) {
		t.Fatalf("per-attempt bounds=%+v, want only the conflicting 100ms request on each attempt", retry.Bounds)
	}
	target.Statements = append(target.Statements, statementOf("lock table things in access exclusive mode", "things", "AccessExclusiveLock", 300*time.Millisecond))
	retry = readRetry(target, proof, child)
	retry.attachContention(target, waits, []uint32{80})
	if len(retry.Bounds) != 2 || slices.ContainsFunc(retry.Bounds, func(b phaseBound) bool {
		return b.Known || !strings.Contains(b.Source, "unresolved request attribution")
	}) {
		t.Fatalf("ambiguous attempts falsely pin a request bound: %+v", retry.Bounds)
	}
	if note := retry.note("proof"); !strings.Contains(note, "distinct attempt 1") || !strings.Contains(note, "distinct attempt 2") || !strings.Contains(note, "unresolved request attribution") {
		t.Errorf("retry note does not qualify each attempt's ambiguous candidates: %s", note)
	}
}

func TestWaitingProbeSampleBelongsOnlyToItsOwnSendWindow(t *testing.T) {
	t.Parallel()
	at := time.Now()
	p := probes{}
	p.record(probeRun{pid: 77, start: at, end: at.Add(time.Millisecond), result: probeResult{Kind: holdWrite}})
	p.record(probeRun{pid: 77, start: at.Add(2 * time.Millisecond), end: at.Add(4 * time.Millisecond), result: probeResult{Kind: holdWrite}})
	results := p.results([]observation{{Client: at.Add(3 * time.Millisecond), WaitingProbes: []int32{77}}})
	if results[0].ObservedWaiting || !results[1].ObservedWaiting {
		t.Errorf("waiting attribution=%+v, want only the second probe", results)
	}
}

func TestSequenceServingHolderDoesNotAdvanceInput(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "sequence_state", "select 1;")
	ctx := judgingContext(t)
	execOn(t, c, target.Template, "create sequence final_value minvalue 1 maxvalue 2 start 2 no cycle;")
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	cat, err := readCatalog(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	h, err := startHolders(ctx, c.server, target.Template, cat.byName["final_value"], []string{holdRead, holdWrite})
	if err != nil {
		t.Fatal(err)
	}
	defer h.release()
	var value int64
	var called bool
	if err := conn.QueryRow(ctx, "select last_value,is_called from final_value").Scan(&value, &called); err != nil {
		t.Fatal(err)
	}
	if value != 2 || called {
		t.Fatalf("holder changed sequence input: value=%d called=%t; want 2,false", value, called)
	}
	h.release()
	if err := conn.QueryRow(ctx, "select nextval('final_value')").Scan(&value); err != nil || value != 2 {
		t.Errorf("migration's first nextval=%d, error=%v; want the unchanged final value 2", value, err)
	}
	p := probes{ctx: ctx, relation: cat.byName["final_value"], reader: time.Second}
	probe, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close(ctx)
	if _, err := p.probe(probe, p.command(probe, holdWrite), "granted", transactionKey{}, false); err != nil {
		t.Fatalf("nonmutating probe failed on the exhausted NO CYCLE sequence: %v", err)
	}
	var after int64
	if err := conn.QueryRow(ctx, "select last_value from final_value").Scan(&after); err != nil || after != 2 {
		t.Errorf("writer probe changed exhausted sequence: value=%d error=%v", after, err)
	}
}

func TestObserverRefusesMissingBackendCoverage(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "missing_coverage", "update things set kind='committed' where id=1;",
		"insert into things(id,kind) values(1,'before');")
	for _, coverage := range []string{"committing_backend", "no_backend", "unrelated_backend", "observer_error", "cancelled"} {
		t.Run(coverage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(judgingContext(t))
			defer cancel()
			var control *pgx.Conn
			var committedPID int32
			var effect string
			var sampled, unrelated bool
			workEnded := false
			observerError := errors.New("the completion census failed")
			run := c.timedRun(ctx, target, runOptions{Kind: coverage,
				ControlForTest:   func(conn *pgx.Conn) { control = conn },
				CompletedForTest: func() { workEnded = true },
				ObserveForTest: func(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []int32, droppedOID uint32) (observation, error) {
					if !slices.Contains(scope.Excluded, int32(control.PgConn().PID())) {
						return observation{}, errors.New("the trusted control was not excluded before the child started")
					}
					for {
						var committed bool
						if err := control.QueryRow(ctx, "select exists (select from public."+versionTable+" where version=$1)", target.Migration.Version).Scan(&committed); err != nil {
							return observation{}, err
						}
						if committed {
							break
						}
					}
					if err := control.QueryRow(ctx, "select kind from public.things where id=1").Scan(&effect); err != nil {
						return observation{}, err
					}
					audit, err := readAudit(ctx, control)
					if err != nil {
						return observation{}, err
					}
					for _, row := range audit {
						if row.Version == int64(target.Migration.Version) && row.LockType == "relation" {
							committedPID = row.PID
							break
						}
					}
					if coverage == "unrelated_backend" {
						scope.Excluded = nil
					}
					sample, err := observe(ctx, conn, scope, probes, droppedOID)
					if err != nil {
						return sample, err
					}
					if !workEnded {
						sample.Backends, sample.Locks = nil, nil
						return sample, nil
					}
					sampled = sampled || slices.ContainsFunc(sample.Backends, func(backend backendState) bool { return backend.PID == committedPID })
					switch coverage {
					case "no_backend":
						sample.Backends, sample.Locks = nil, nil
					case "unrelated_backend":
						sample.Backends = slices.DeleteFunc(sample.Backends, func(backend backendState) bool { return backend.PID == committedPID })
						sample.Locks = slices.DeleteFunc(sample.Locks, func(lock lockRow) bool { return lock.PID == committedPID })
						unrelated = unrelated || slices.ContainsFunc(sample.Backends, func(backend backendState) bool {
							return backend.PID == int32(control.PgConn().PID()) && backend.PID != committedPID
						})
					case "observer_error":
						return sample, observerError
					case "cancelled":
						cancel()
						return sample, ctx.Err()
					}
					return sample, nil
				}})
			if effect != "committed" || committedPID == 0 || !sampled {
				t.Fatalf("the fast migration's committed effect or retained backend was lost: effect=%q commit pid=%d sampled=%t run=%+v", effect, committedPID, sampled, run)
			}
			if len(run.Children) != 1 {
				t.Fatalf("children=%+v; want one fast migration child", run.Children)
			}
			child := run.Children[0]
			if coverage == "observer_error" || coverage == "cancelled" {
				if len(run.Failures) == 0 || child.Exit == 0 || child.Interrupted == "" || run.Retried {
					t.Fatalf("a failed completion observation passed or left a live child: %+v", run)
				}
				return
			}
			if child.Exit != 0 || child.Interrupted != "" {
				t.Fatalf("the fast migration child did not complete: %+v", child)
			}
			if coverage != "no_backend" {
				commit := versionCommit(t, &run, target.Migration)
				if !slices.ContainsFunc(commit, func(row auditRow) bool { return row.PID == committedPID }) {
					t.Fatalf("the completed run lost its version commit backend %d: %+v", committedPID, commit)
				}
			}
			switch coverage {
			case "committing_backend":
				if len(run.Failures) != 0 || !slices.Contains(child.Backends, committedPID) {
					t.Fatalf("the independently observed committing backend did not cover its fast migration: %+v", run)
				}
			case "no_backend":
				if len(run.Failures) == 0 || len(child.Backends) != 0 {
					t.Fatalf("a successful child with no independent backend census passed: %+v", run)
				}
				if !strings.Contains(strings.Join(run.Failures, "; "), "backend coverage") {
					t.Fatalf("missing backend coverage failed for another reason: %+v", run)
				}
			case "unrelated_backend":
				if !unrelated || len(child.Backends) != 0 || len(run.Failures) == 0 {
					t.Fatalf("an unrelated backend substituted for the committing backend: unrelated=%t run=%+v", unrelated, run)
				}
				if !strings.Contains(strings.Join(run.Failures, "; "), "backend coverage") {
					t.Fatalf("unrelated backend coverage failed for another reason: %+v", run)
				}
			}
		})
	}
	for _, failure := range []string{"acknowledgment_eof", "invalid_acknowledgment", "cancelled_before_acknowledgment"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(judgingContext(t))
			database := c.server.nextName("handshake")
			if err := c.server.create(ctx, database, target.Template); err != nil {
				cancel()
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := c.server.drop(context.WithoutCancel(ctx), database); err != nil {
					t.Errorf("drop the handshake database: %v", err)
				}
			})
			ch, err := c.startChild(ctx, failure, database, c.server.nextName("a"), target.Set, runOptions{watchCompletion: true})
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			defer func() {
				cancel()
				testwait.Receive(t, "the handshake child's cleanup", ch.done)
			}()
			if err := testwait.Receive(t, "the child to finish migration work", ch.completed); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ch.done:
				t.Fatalf("the child closed its pool before acknowledgment: %+v", ch.run)
			default:
			}
			switch failure {
			case "acknowledgment_eof":
				err = ch.acknowledge.Close()
			case "invalid_acknowledgment":
				_, err = ch.acknowledge.Write([]byte{2})
			case "cancelled_before_acknowledgment":
				cancel()
			}
			if err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the unacknowledged child to fail", ch.done)
			if ch.run.Exit == 0 || ch.run.exhaustedAttempts(target.Migration.Name) {
				t.Fatalf("an unacknowledged completion succeeded or proved retry exhaustion: %+v", ch.run)
			}
			if failure == "cancelled_before_acknowledgment" {
				if ch.run.Interrupted != context.Canceled.Error() {
					t.Errorf("cancelled handshake interruption=%q; want context cancellation", ch.run.Interrupted)
				}
			} else if ch.run.Error == "" || ch.run.CompletionError == "" || ch.run.Interrupted != "" {
				t.Errorf("handshake I/O failure lost its logged completion error or became cancellation: %+v", ch.run)
			}
		})
	}
	t.Run("early_apply_error", func(t *testing.T) {
		launcher := filepath.Join(t.TempDir(), "early-apply-error")
		quotedBinary := "'" + strings.ReplaceAll(c.applyBinary, "'", "'\\''") + "'"
		script := "#!/bin/sh\n" + databaseURLVariable + "='postgres://127.0.0.1/refused?pool_max_conns=1'\nexport " + databaseURLVariable + "\nexec " + quotedBinary + " \"$@\"\n"
		syscall.ForkLock.RLock()
		err := os.WriteFile(launcher, []byte(script), 0o755)
		syscall.ForkLock.RUnlock()
		if err != nil {
			t.Fatal(err)
		}
		original := c.applyBinary
		c.applyBinary = launcher
		defer func() { c.applyBinary = original }()
		watched := c.watch(judgingContext(t), target, target.Template, "early apply error", nil, nil, runOptions{})
		if watched.observe == nil || watched.child.Exit == 0 || watched.child.Interrupted != "" ||
			!strings.Contains(watched.child.Error, "sets pool_max_conns") {
			t.Fatalf("an early apply error lost its original refusal or passed without a completion signal: observer=%v child=%+v", watched.observe, watched.child)
		}
	})
}

func TestConcurrentIndexOnMaterializedViewGetsAConflictingHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setup string
		kind        string
		holders     []string
	}{
		{"table", "create table saved(id int); insert into saved values(1);", "r", []string{holdRead, holdWrite}},
		{"materialized_view", "create materialized view saved as select 1 as id;", "m", []string{holdAccessExclusive}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := judgingContext(t)
			c, target := runtimeTarget(t, row.name, "-- pgmigrate:non-transactional\ncreate index concurrently if not exists saved_id on saved(id);\n", row.setup)
			selection := selectRelations(target.Statements, nil, target.Catalog)
			proof, _, err := c.proofOptions(target, migrationResult{Selection: selection})
			if err != nil || proof == nil || proof.Relation.Name != "saved" || proof.Relation.Kind != row.kind || !slices.Equal(proof.Holders, row.holders) {
				t.Fatalf("proof=%+v error=%v; want holders %v on saved", proof, err, row.holders)
			}
			h, err := startHolders(ctx, c.server, target.Template, proof.Relation, proof.Holders)
			if err != nil {
				t.Fatal(err)
			}
			defer h.release()
			conn, err := c.server.connect(ctx, target.Template)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			if _, err := conn.Exec(ctx, "set lock_timeout='100ms'"); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, "create index concurrently if not exists saved_id on saved(id)"); err == nil || !strings.Contains(err.Error(), "SQLSTATE 55P03") {
				t.Fatalf("the selected holders did not block the actual concurrent build: %v", err)
			}
			h.release()
			if _, err := conn.Exec(ctx, "drop index if exists saved_id"); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, "create index concurrently if not exists saved_id on saved(id)"); err != nil {
				t.Fatalf("the same build did not complete after holder release: %v", err)
			}
			var valid bool
			if err := conn.QueryRow(ctx, "select indisvalid from pg_index where indexrelid='saved_id'::regclass").Scan(&valid); err != nil || !valid {
				t.Errorf("completed index valid=%t error=%v", valid, err)
			}
		})
	}
}
