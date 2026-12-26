package main

import (
	"context"
	"io"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCollectorProgressesWhileProbeStartupIsBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(judgingContext(t))
	defer cancel()
	c := testChecker(t, io.Discard)
	database := c.server.nextName("collector_progress")
	if err := c.server.create(ctx, database, "template1"); err != nil {
		t.Fatal(err)
	}
	control, err := c.server.connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(context.WithoutCancel(ctx))
	if _, err := control.Exec(ctx, `create table things(id integer); create table startup(id integer); create table progressed(id integer)`); err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(ctx, "begin; lock table things in row exclusive mode"); err != nil {
		t.Fatal(err)
	}
	observer, err := c.server.trustedConnect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.WithoutCancel(ctx))
	var excluded []int32
	rows, err := observer.Query(ctx, `select pid from pg_catalog.pg_stat_activity where datname = pg_catalog.current_database()`)
	if err != nil {
		t.Fatal(err)
	}
	if excluded, err = pgx.CollectRows(rows, pgx.RowTo[int32]); err != nil {
		t.Fatal(err)
	}
	cat, err := readCatalog(ctx, observer)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(t.TempDir()+"/ownership", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := os.Open(writer.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	invocation := newOwnershipInvocation(ctx, "progress", "applying", writer)
	var opened *store.Store
	var copied *pgxpool.Pool
	defer func() {
		invocation.sealAndJoin()
		if copied != nil {
			copied.Close()
		}
		if opened != nil {
			opened.Pool.Close()
		}
		if err := invocation.closeWriter(); err != nil {
			t.Error(err)
		}
		if err := invocation.err(); err != nil {
			t.Error(err)
		}
	}()
	opened, err = store.Open(ctx, c.server.databaseURL(database), store.WithConnectionObservationForTest(invocation.hooks()))
	if err != nil {
		t.Fatal(err)
	}
	pooled, err := opened.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pooled.Release()
	known := pooled.Conn()
	if _, err := known.Exec(ctx, "begin"); err != nil {
		t.Fatal(err)
	}
	knownPID := int32(known.PgConn().PID())
	waiting := make(chan error, 1)
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		_, err := known.Exec(ctx, "lock table things in share mode")
		waiting <- err
	}()
	defer func() {
		select {
		case <-waitDone:
		default:
			cancel()
			<-waitDone
		}
	}()
	collector := newOwnershipCollector(newOwnershipReader(ledger, "progress", "applying"), "progress", "applying")
	scope := observerScope{Excluded: excluded}
	var retained []qualifiedRead
	read := func(probes []backendIdentity) qualifiedRead {
		t.Helper()
		q, err := collector.read(ctx, observer, scope, probes, 0, observe)
		if err != nil {
			t.Fatal(err)
		}
		retained = append(retained, q)
		return q
	}
	var initial qualifiedRead
	var applying applyingTxKey
	testwait.Until(t, "the known applying transaction's real SHARE wait", func() (bool, bool) {
		initial = read(nil)
		for _, row := range initial.applyingRows() {
			if row.Row.PID == knownPID && row.Row.Relation == cat.byName["things"].OID && row.Row.Mode == "ShareLock" && !row.Row.Granted {
				applying = row.Key
				return true, true
			}
		}
		return false, false
	})
	p := &probes{ctx: ctx, server: c.server, database: database, relation: cat.byName["things"], run: "progress", reader: time.Second}
	if err := p.ensureLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	startupReady, releaseStartup := make(chan int32, 1), make(chan struct{})
	var once atomic.Bool
	p.connectForTest = func(ctx context.Context, conn *pgx.Conn) error {
		if !once.CompareAndSwap(false, true) {
			return nil
		}
		if _, err := conn.Exec(ctx, `set application_name='looks_like_an_apply_child'; begin; lock table startup in share mode`); err != nil {
			return err
		}
		startupReady <- int32(conn.PgConn().PID())
		select {
		case <-releaseStartup:
		case <-ctx.Done():
			return ctx.Err()
		}
		_, err := conn.Exec(ctx, "rollback")
		return err
	}
	ended := make(chan struct{})
	finished := false
	defer func() {
		if !finished {
			close(ended)
			close(releaseStartup)
			if err := p.finish(true); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		}
	}()
	p.startQueuedFor(applying)
	startupPID := testwait.Receive(t, "one probe's blocked startup", startupReady)
	q := read(p.identities())
	if stateForTransaction(q, applying).state != resolvedPresent {
		t.Fatalf("probe startup ended or hid the known applying transaction: %+v", q)
	}
	if !slices.ContainsFunc(q.raw.Locks, func(row lockRow) bool {
		return row.PID == startupPID && row.Relation == cat.byName["startup"].OID && row.Mode == "ShareLock" && row.Granted
	}) {
		t.Fatal("the opposite control produced no raw startup lock")
	}
	for _, row := range q.applyingRows() {
		if row.Row.PID == startupPID {
			t.Fatal("probe startup supplied applying evidence")
		}
	}
	copied, err = pgxpool.NewWithConfig(ctx, opened.Pool.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	newPooled, err := copied.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer newPooled.Release()
	fresh := newPooled.Conn()
	if _, err := fresh.Exec(ctx, "begin; insert into progressed values(2)"); err != nil {
		t.Fatal(err)
	}
	newPID := int32(fresh.PgConn().PID())
	q = read(p.identities())
	if !slices.ContainsFunc(q.applyingRows(), func(row qualifiedLockRow) bool {
		return row.Row.PID == newPID && row.Row.Relation == cat.byName["progressed"].OID && row.Row.Granted
	}) {
		t.Fatal("the newly published applying incarnation did not advance at the next ordinary boundary")
	}
	if stateForTransaction(q, applying).state != resolvedPresent {
		t.Fatal("new applying work or pending startup falsely ended the earlier transaction")
	}
	if _, err := control.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the known applying transaction to receive SHARE while startup remains blocked", func() (bool, bool) {
		q = read(p.identities())
		for _, row := range q.applyingRows() {
			if row.Key == applying && row.Row.Relation == cat.byName["things"].OID && row.Row.Mode == "ShareLock" && row.Row.Granted {
				return true, true
			}
		}
		return false, false
	})
	p.startLoopsFor(applying, ended)
	testwait.Until(t, "a registered writer probe to wait on the granted migration lock", func() (bool, bool) {
		q = read(p.identities())
		waiting := len(q.raw.WaitingProbes) != 0
		return waiting, waiting
	})
	if _, err := fresh.Exec(ctx, "commit"); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the known applying lock request", waiting); err != nil {
		t.Fatal(err)
	}
	if _, err := known.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	close(ended)
	close(releaseStartup)
	finished = true
	if err := p.finish(false); err != nil {
		t.Fatal(err)
	}
	for _, result := range p.qualifiedResults(retained) {
		if result.Err != "" {
			t.Errorf("probe owner lost its normal completion: %+v", result)
		}
	}
	if invocation.err() != nil {
		t.Fatal(invocation.err())
	}
	t.Logf("startup pid %d remained unpublished while known pid %d retained its real wait/grant and newly published pid %d executed its own write", startupPID, knownPID, newPID)
}
