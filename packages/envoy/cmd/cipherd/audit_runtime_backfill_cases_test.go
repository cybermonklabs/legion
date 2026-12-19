//go:build multiprocess

package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (b bfrScenario) authority(t *testing.T) {
	r := b.fresh(t)
	bfrStop(r)
	ids := bfrRows(r, 2, "", "")
	role, passfile, dsn := bfrRestricted(t, r)
	if b.seed == "backfill-restricted-insert" {
		bfrExec(t, r.db, "grant insert on audit_facts_backfill to "+pgx.Identifier{role}.Sanitize())
	}
	var read, write bool
	if r.db.QueryRow(context.Background(), `select has_table_privilege($1,'audit_facts_backfill','SELECT'),has_table_privilege($1,'audit_facts_backfill','INSERT')`, role).Scan(&read, &write) != nil {
		t.Fatal("observe actual fixture ACL")
	}
	relay, proxied := bfrRelay(t, dsn)
	p := b.start(t, proxied, "PGPASSFILE="+passfile).result(t)
	b.recordRun("restricted-login", p)
	cliInserted := false
	for _, s := range relay.Statements() {
		cliInserted = cliInserted || strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.SQL)), "insert into audit_facts_backfill")
	}
	beforePrivileged := r.count(`select count(*) from audit_facts_backfill`)
	cliRefused := p.valid && p.code == 1 && !p.receipt.Complete && p.receipt.Inserted == 0 && p.receipt.Remaining == nil &&
		p.receipt.SessionUser == "" && p.receipt.CurrentUser == "" && p.receipt.SchemaDigest == "" && !cliInserted && beforePrivileged == 0 &&
		strings.Contains(p.stderr, "cipher migration bootstrap required:") && strings.Contains(p.stderr, "cannot SET ROLE cipher_migrate")
	// Exercise the table ACL independently of the CLI's earlier authority refusal.
	restricted, err := pgx.Connect(context.Background(), dsn+"&passfile="+url.QueryEscape(passfile))
	if err != nil {
		t.Fatal("connect as the actual restricted fixture LOGIN")
	}
	defer restricted.Close(context.Background())
	var sessionUser, currentUser string
	if restricted.QueryRow(context.Background(), `select session_user,current_user`).Scan(&sessionUser, &currentUser) != nil || sessionUser != role || currentUser != role {
		t.Fatal("the restricted connection did not retain its actual LOGIN identity")
	}
	tag, insertErr := restricted.Exec(context.Background(), `insert into audit_facts_backfill(source_generation,audit_id,at,facts,frozen_at)
		select source_generation,id,at,'{}'::jsonb,clock_timestamp() from audit where id=any($1::bigint[])`, ids)
	var pgErr *pgconn.PgError
	denied := errors.As(insertErr, &pgErr) && pgErr.Code == "42501"
	inserted := tag.RowsAffected()
	afterRestricted := r.count(`select count(*) from audit_facts_backfill`)
	b.judge("backfill-authority", "database-denies-real-restricted-insert", cliRefused && read && !write && denied && inserted == 0 && afterRestricted == 0, "the CLI refuses unprepared migration authority and the restricted PostgreSQL connection independently receives 42501 with zero side rows", map[string]any{"select_acl": read, "insert_acl": write, "exit": p.code, "cli_bootstrap_refused": cliRefused, "cli_insert_attempted": cliInserted, "insert_sqlstate_42501": denied, "direct_inserted": inserted, "side_rows_before_direct": beforePrivileged, "side_rows_after_direct": afterRestricted})
	if b.seed == "backfill-restricted-insert" {
		b.judge("seed-fault-observed", "restricted-login-actually-writes", cliRefused && write && insertErr == nil && inserted == 2 && afterRestricted == 2, "the injected ACL fault permits the real restricted connection to insert two rows while CLI preflight still refuses it", map[string]any{"insert_acl": write, "inserted": inserted, "actual_side_rows": afterRestricted, "cli_bootstrap_refused": cliRefused})
	}
	wrong := writeTempFile(t, "backfill-wrong-pgpass", []byte("*:*:*:"+role+":not-the-fixture-password\n"))
	if os.Chmod(wrong, 0600) != nil {
		t.Fatal("protect wrong-password fixture")
	}
	bad := b.start(t, dsn, "PGPASSFILE="+wrong).result(t)
	b.recordRun("wrong-passfile", bad)
	b.judge("backfill-authority", "actual-authentication-hook", bad.code == 1 && bad.valid && !bad.receipt.Complete && bad.receipt.SessionUser == "" && strings.Contains(bad.stderr, "authentication failed"), "the real password hook rejects the wrong passfile before a work login is observed", map[string]any{"exit": bad.code, "receipt_valid": bad.valid, "login_observed": bad.receipt.SessionUser != "", "authentication_refused": strings.Contains(bad.stderr, "authentication failed")})
	var schema string
	if r.db.QueryRow(context.Background(), `select current_schema()`).Scan(&schema) != nil {
		t.Fatal("read fixture schema before removing restricted access")
	}
	bfrExec(t, r.db, "revoke usage on schema "+pgx.Identifier{schema}.Sanitize()+" from "+pgx.Identifier{role}.Sanitize())
	left := bfrMissing(r)
	good := b.command(t, r, "privileged-after-denial", nil)
	b.judge("backfill-authority", "supplied-job-login-writes", good.complete(left) && bfrMissing(r) == 0, "the supplied migration-login command fills only the remaining rows after the denied attempt", map[string]any{"remaining_before": left, "inserted": good.receipt.Inserted, "remaining_after": bfrMissing(r)})
}

// bfrHold holds the fixture barrier on a connection of its own. PostgreSQL keeps one snapshot of
// pg_stat_activity for a whole transaction, so a holder opened on r.db would freeze every later
// waiter and cleanup observation made through r.db at the moment the barrier was taken.
func bfrHold(t *testing.T, r *writerRig, id int64) pgx.Tx {
	t.Helper()
	bfrExec(t, r.db, `create schema if not exists backfill_test;create function backfill_test.bfr_insert_waits() returns trigger language plpgsql as $$begin
		perform set_config('lock_timeout','0',true);perform pg_advisory_xact_lock(712312305);return new;end$$`)
	bfrExec(t, r.db, fmt.Sprintf(`create trigger bfr_insert_waits before insert on audit_facts_backfill for each row when(new.audit_id=%d) execute function backfill_test.bfr_insert_waits()`, id))
	conn, err := pgx.Connect(context.Background(), storetest.AdminURL(t, r.dbURL))
	if err != nil {
		t.Fatal("open owned batch barrier connection")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	holder, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatal("start owned batch barrier")
	}
	if _, err := holder.Exec(context.Background(), `select pg_advisory_xact_lock(712312305)`); err != nil {
		t.Fatal("hold owned batch barrier")
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	return holder
}

// bfrHolderWaiters is one observation of the backfill INSERT backends blocked by the fixture barrier.
func bfrHolderWaiters(t *testing.T, r *writerRig, holder pgx.Tx) []int32 {
	t.Helper()
	holderPID := int32(holder.Conn().PgConn().PID())
	rows, err := r.db.Query(context.Background(), `select pid from pg_stat_activity where $1=any(pg_blocking_pids(pid)) and query like 'insert into audit_facts_backfill%' order by pid`, holderPID)
	if err != nil {
		t.Fatal("observe actual batch lock wait")
	}
	var ids []int32
	for rows.Next() {
		var pid int32
		if rows.Scan(&pid) != nil {
			t.Fatal("read waiting backend PID")
		}
		ids = append(ids, pid)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal("read actual waiting backends")
	}
	return ids
}

func bfrWaiters(t *testing.T, r *writerRig, holder pgx.Tx, n int) []int32 {
	t.Helper()
	return testwait.Until(t, "the actual backfill INSERT to wait behind the fixture barrier", func() ([]int32, bool) {
		ids := bfrHolderWaiters(t, r, holder)
		return ids, len(ids) >= n
	})
}

func bfrDropHold(t *testing.T, r *writerRig, holder pgx.Tx) {
	t.Helper()
	_ = holder.Rollback(context.Background())
	bfrExec(t, r.db, `drop trigger bfr_insert_waits on audit_facts_backfill;drop function backfill_test.bfr_insert_waits()`)
}

func (b bfrScenario) cancellation(t *testing.T) {
	// A fatal setup inside one signal's subtest stops only that subtest, so the parent fails too:
	// otherwise run would count a signal that was never judged as a complete case.
	finished := true
	for _, signal := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		complete := false
		t.Run(signal.String(), func(t *testing.T) {
			r := b.fresh(t)
			bfrStop(r)
			ids := bfrRows(r, 1003, "", "")
			holder := bfrHold(t, r, ids[len(ids)-1])
			p := b.start(t, storetest.MigrationURL(t, r.dbURL))
			pid := bfrWaiters(t, r, holder, 1)[0]
			committed := bfrWinners(t, r.db)
			noListener := bfrNoListener(t, p.cmd.Process.Pid)
			b.judge("backfill-database-only", "no-serving-listener-"+signal.String(), noListener, "the held actual command owns no listening TCP socket", map[string]bool{"owned_listener_absent": noListener})
			start := time.Now()
			if p.cmd.Process.Signal(signal) != nil {
				t.Fatal("signal the actual held command")
			}
			bounded := true
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
				bounded = false
				_ = p.cmd.Process.Kill()
				<-p.done
			}
			result := p.result(t)
			elapsed := time.Since(start)
			gone := auditWait(max(time.Duration(0), 5*time.Second-time.Since(start)), func() bool {
				var alive bool
				if r.db.QueryRow(context.Background(), `select exists(select from pg_stat_activity where pid=$1)`, pid).Scan(&alive) != nil {
					t.Fatal("observe cancellation cleanup")
				}
				return !alive
			})
			beforeRelease := bfrWinners(t, r.db)
			bfrDropHold(t, r, holder)
			b.recordRun("cancel-"+signal.String(), result)
			b.judge("backfill-cancel", "held-query-"+signal.String(), bounded && gone && elapsed <= 5*time.Second && result.valid && result.code == 1 && !result.receipt.Complete && result.receipt.Remaining == nil && result.receipt.Inserted == int64(len(committed)) && len(committed) > 0 && len(committed) < len(ids) && reflect.DeepEqual(committed, beforeRelease) && noListener, "signal ends process/backend within five seconds while the lock remains held; only earlier committed winners survive", map[string]any{"process_within_bound": bounded, "elapsed_ns": elapsed.Nanoseconds(), "backend_released_while_held": gone, "committed_before_signal": len(committed), "side_rows_after_signal": len(beforeRelease), "earlier_winners_equal": reflect.DeepEqual(committed, beforeRelease), "reported_inserted": result.receipt.Inserted, "complete": result.receipt.Complete, "receipt_valid": result.valid, "owned_listener_absent": noListener})
			left := bfrMissing(r)
			retry := b.command(t, r, "retry-after-"+signal.String(), nil)
			b.judge("backfill-cancel", "retry-"+signal.String(), retry.complete(left) && bfrMissing(r) == 0 && bfrKeeps(committed, bfrWinners(t, r.db)), "retry fills precisely the rolled-back batch and keeps earlier winners", map[string]any{"inserted": retry.receipt.Inserted, "missing_before_retry": left, "remaining": bfrMissing(r), "earlier_winners_kept": bfrKeeps(committed, bfrWinners(t, r.db))})
			complete = true
		})
		finished = finished && complete
	}
	if !finished {
		t.FailNow()
	}
}

func (b bfrScenario) atomicity(t *testing.T) {
	r := b.fresh(t)
	bfrStop(r)
	ids := bfrRows(r, 1003, "", "")
	last := ids[len(ids)-1]
	bfrExec(t, r.db, `create schema if not exists backfill_test;create function backfill_test.bfr_commit_refused() returns trigger language plpgsql as $$begin raise exception 'scenario deferred commit refusal' using errcode='23514';end$$`)
	bfrExec(t, r.db, fmt.Sprintf(`create constraint trigger bfr_commit_refused after insert on audit_facts_backfill deferrable initially deferred for each row when(new.audit_id=%d) execute function backfill_test.bfr_commit_refused()`, last))
	relay, dsn := bfrRelay(t, storetest.MigrationURL(t, r.dbURL))
	failed := b.commandDSN(t, r, "deferred-commit", dsn, nil)
	winners := bfrWinners(t, r.db)
	insertBeforeCommit := false
	commitFailed := false
	for _, tx := range relay.Transactions() {
		inserted := false
		for _, s := range tx.Statements {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.SQL)), "insert into audit_facts_backfill") && strings.HasPrefix(s.Tag, "INSERT") {
				inserted = true
			}
			if strings.EqualFold(strings.TrimSpace(s.SQL), "commit") && s.Code == "23514" {
				commitFailed = true
				insertBeforeCommit = inserted
			}
		}
	}
	rollbackOK := failed.valid && failed.code == 1 && !failed.receipt.Complete && failed.receipt.Remaining == nil && failed.receipt.Inserted == int64(len(winners)) && len(winners) == 1000 && bfrMissing(r) == 3 && insertBeforeCommit && commitFailed
	b.judge("backfill-batch-atomicity", "deferred-commit-fails-after-insert", rollbackOK, "a successful second-batch INSERT followed by deferred COMMIT refusal leaves none of that batch and reports only earlier commits", map[string]any{"deferred_commit_sqlstate": commitFailed, "insert_completed_before_failed_commit": insertBeforeCommit, "side_rows": len(winners), "reported_committed_new": failed.receipt.Inserted, "remaining": bfrMissing(r), "complete": failed.receipt.Complete})
	if b.seed == "backfill-deferred-commit" {
		b.judge("seed-fault-observed", "deferred-commit-sqlstate", insertBeforeCommit && commitFailed && strings.Contains(failed.stderr, "SQLSTATE 23514"), "the actual INSERT executes before the injected deferred COMMIT refusal, SQLSTATE 23514", map[string]bool{"insert_completed": insertBeforeCommit, "deferred_commit_refused": commitFailed, "expected_sqlstate": strings.Contains(failed.stderr, "SQLSTATE 23514")})
	}
	bfrExec(t, r.db, `drop trigger bfr_commit_refused on audit_facts_backfill;drop function backfill_test.bfr_commit_refused()`)
	retry := b.command(t, r, "retry-deferred-commit", nil)
	b.judge("backfill-batch-atomicity", "retry-commits-whole-batch", retry.complete(3) && bfrMissing(r) == 0 && bfrKeeps(winners, bfrWinners(t, r.db)), "after the ordinary fault is removed the three-row batch actually commits, not merely executes", map[string]any{"retry_exit": retry.code, "retry_inserted": retry.receipt.Inserted, "remaining": bfrMissing(r), "earlier_winners_kept": bfrKeeps(winners, bfrWinners(t, r.db))})
}

func (b bfrScenario) lateCommit(t *testing.T) {
	r := b.fresh(t)
	bfrStop(r)
	// A complete page of existing winners must not terminate a later walk.
	bfrRows(r, 1000, "", "")
	first := b.command(t, r, "all-winner-prefix", nil)
	prefix := bfrWinners(t, r.db)
	late, err := pgx.Connect(context.Background(), storetest.AdminURL(t, r.dbURL))
	if err != nil {
		t.Fatal("open lower-id late transaction")
	}
	defer late.Close(context.Background())
	tx, err := late.Begin(context.Background())
	if err != nil {
		t.Fatal("begin lower-id late transaction")
	}
	defer tx.Rollback(context.Background())
	var low int64
	if tx.QueryRow(context.Background(), `insert into audit(kind,actor,detail) values('grant.revoked','fixture','{}'::jsonb) returning id`).Scan(&low) != nil {
		t.Fatal("reserve genuine lower-id uncommitted audit row")
	}
	ids := bfrRows(r, 1003, "", "")
	holder := bfrHold(t, r, ids[len(ids)-1])
	relay, dsn := bfrRelay(t, storetest.MigrationURL(t, r.dbURL))
	p := b.start(t, dsn)
	_ = bfrWaiters(t, r, holder, 1)
	if tx.Commit(context.Background()) != nil {
		t.Fatal("commit the genuine lower-id row behind the walk")
	}
	bfrDropHold(t, r, holder)
	result := p.result(t)
	b.recordRun("lower-id-late-commit", result)
	var filled int
	if r.db.QueryRow(context.Background(), `select count(*) from audit_facts_backfill where audit_id=$1`, low).Scan(&filled) != nil {
		t.Fatal("observe lower-id reconciliation")
	}
	counts := bfrCountStatements(relay)
	b.judge("backfill-completion", "fresh-all-generation-observation", first.complete(1000) && result.complete(1004) && filled == 1 && bfrMissing(r) == 0 && counts >= 2 && bfrKeeps(prefix, bfrWinners(t, r.db)), "walk passes winners, then restarts after the first fresh count sees a lower-id late commit, and drains it", map[string]any{"lower_id": low, "late_row_filled": filled == 1, "fresh_count_executions": counts, "remaining": bfrMissing(r), "committed_new": result.receipt.Inserted, "prefix_winners_kept": bfrKeeps(prefix, bfrWinners(t, r.db))})
}

func (b bfrScenario) race(t *testing.T, r *writerRig, earlier map[string]bfrWinner) {
	ids := bfrRows(r, 1003, "", "")
	holder := bfrHold(t, r, ids[0])
	before := r.count(`select count(*) from audit_facts_backfill`)
	a := b.start(t, storetest.MigrationURL(t, r.dbURL))
	c := b.start(t, storetest.MigrationURL(t, r.dbURL))
	// An overwriting control can make one command wait on the other, or end with 55P03/40001.
	// So the overlap observation is bounded and also ends when either real command exits.
	var waiters []int32
	observed := auditWait(30*time.Second, func() bool {
		exited := false
		select {
		case <-a.done:
			exited = true
		case <-c.done:
			exited = true
		default:
		}
		waiters = bfrHolderWaiters(t, r, holder)
		return len(waiters) >= 2 || exited
	})
	bfrDropHold(t, r, holder)
	ra, rc := a.result(t), c.result(t)
	b.recordRun("race-a", ra)
	b.recordRun("race-b", rc)
	middle := bfrWinners(t, r.db)
	left := bfrMissing(r)
	finish := b.command(t, r, "race-final-reconciliation", nil)
	after := bfrWinners(t, r.db)
	valid := func(p bfrResult) bool {
		return p.complete(-1) || p.valid && p.code == 1 && !p.receipt.Complete && strings.Contains(p.stderr, "SQLSTATE 40001")
	}
	inserted := ra.receipt.Inserted + rc.receipt.Inserted + finish.receipt.Inserted
	if !observed {
		b.e.unknown("backfill-winner", "two-real-commands-race", "two holder waiters or a real command exit", "neither occurred within the 30-second harness bound")
		return
	}
	b.judge("backfill-winner", "two-real-commands-race", len(waiters) == 2 && valid(ra) && valid(rc) && finish.complete(left) && inserted == int64(len(after)-before) && bfrMissing(r) == 0 && bfrKeeps(earlier, after) && bfrKeeps(middle, after), "two overlapping commands preserve first winners and count only their own committed new rows, including a permitted serialization refusal", map[string]any{"overlapping_waiters": len(waiters), "exits": []int{ra.code, rc.code}, "committed_new_counts": []int64{ra.receipt.Inserted, rc.receipt.Inserted, finish.receipt.Inserted}, "actual_new_winners": len(after) - before, "remaining": bfrMissing(r), "first_winners_kept": bfrKeeps(earlier, after) && bfrKeeps(middle, after)})
}
