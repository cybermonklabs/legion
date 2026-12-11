package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closeAfterProbeStatement closes the real connection after PostgreSQL answers the probe statement.
// The next rollback must fail, without replacing the driver's SQL execution or error handling.
// testdb's reconnectAfterTerminate uses the same query-tracer boundary between real statements.
type closeAfterProbeStatement struct {
	statement    string
	last         string
	completed    bool
	statementErr error
	rollbackErr  error
	closeErr     error
}

func (c *closeAfterProbeStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.last = data.SQL
	return ctx
}

func (c *closeAfterProbeStatement) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if c.last == "rollback" {
		c.rollbackErr = data.Err
		return
	}
	if c.last == c.statement {
		c.completed = true
		c.statementErr = data.Err
		c.closeErr = conn.Close(ctx)
	}
}

func TestProbeRecordsRollbackFailuresAndPreservesStatementErrors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	databaseURL := testdb.DatabaseOn(t, serverURL(t), "", "probe_rollback")
	setup, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setup.Close(ctx) })
	if _, err := setup.Exec(ctx, "create table rollback_probe (id bigint)"); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, relation string
		statementFails bool
	}{
		{"successful_statement", "rollback_probe", false},
		{"failed_statement", "missing_probe", true},
	} {
		for _, kind := range []string{holdRead, holdWrite} {
			t.Run(row.name+"/"+kind, func(t *testing.T) {
				relation := relationInfo{Name: row.relation, Kind: "r"}
				statement, ok := holderStatement(kind, relation)
				if !ok {
					t.Fatal("the table has no probe statement")
				}
				tracer := &closeAfterProbeStatement{statement: statement}
				config, err := pgx.ParseConfig(databaseURL)
				if err != nil {
					t.Fatal(err)
				}
				config.Tracer = tracer
				conn, err := pgx.ConnectConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close(ctx) })
				p := probes{ctx: ctx, relation: relation, run: "rollback-failure", reader: time.Second, running: map[int32]bool{}}
				_, err = p.probe(conn, kind, "granted", transactionKey{}, false)
				if !tracer.completed || tracer.closeErr != nil || tracer.rollbackErr == nil {
					t.Fatalf("the real statement/close/rollback sequence did not complete: completed %t, close %v, rollback %v", tracer.completed, tracer.closeErr, tracer.rollbackErr)
				}
				if (tracer.statementErr != nil) != row.statementFails {
					t.Fatalf("statement error = %v, want failure %t", tracer.statementErr, row.statementFails)
				}
				if !errors.Is(err, tracer.rollbackErr) {
					t.Errorf("the returned error lost the rollback failure: %v", err)
				}
				if row.statementFails {
					var pgErr *pgconn.PgError
					if !errors.Is(err, tracer.statementErr) || !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
						t.Errorf("the returned error lost PostgreSQL's missing-relation failure: %v", err)
					}
				}
				results := p.results(nil)
				if len(results) != 1 || results[0].TimedOut || results[0].Err == "" {
					t.Fatalf("recorded probes = %+v, want one failed probe, not a granted probe or timeout", results)
				}
				if !strings.Contains(results[0].Err, tracer.rollbackErr.Error()) {
					t.Error("the recorded diagnostic lost the rollback failure")
				}
				if row.statementFails && !strings.Contains(results[0].Err, tracer.statementErr.Error()) {
					t.Error("the recorded diagnostic lost the statement failure")
				}
				j := judgement{Probes: results}
				v := j.readProbe()
				if kind == holdWrite {
					v = j.writeBound()
				}
				if v.passed() || len(v.Failures) == 0 {
					t.Error("the probe verdict accepted a failed rollback")
				}
			})
		}
	}
}

// pauseAfterFirstRollback stops the probe loop's goroutine inside its first rollback, after
// PostgreSQL answered it, until resume closes. The test closes the loop's ended channel there,
// so the loop reads the end after a completed probe, whether granted or timed out.
// With closeTerminal it closes the connection once PostgreSQL answers the terminal probe's
// statement, so that probe's rollback fails. It replaces no driver SQL execution or error handling.
type pauseAfterFirstRollback struct {
	statement     string
	closeTerminal bool
	rolledBack    chan error
	resume        <-chan struct{}

	last         string
	statementErr error
	paused       bool
	closeErr     error
}

func (f *pauseAfterFirstRollback) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	f.last = data.SQL
	return ctx
}

func (f *pauseAfterFirstRollback) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	switch {
	case f.last == f.statement:
		f.statementErr = data.Err
		if f.paused && f.closeTerminal {
			f.closeErr = conn.Close(ctx)
		}
	case f.last == "rollback" && !f.paused:
		f.paused = true
		f.rolledBack <- errors.Join(f.statementErr, data.Err)
		<-f.resume
	}
}

// A granted-lock probe stream sends one terminal probe after the observed transaction end only
// when its latest probe timed out. That probe keeps the kind's lock_timeout and runs once.
// Where it waits for a later transaction's lock, or fails, it counts toward the verdicts but
// names no transaction. A grant or an end observed before the first probe sends no terminal probe.
func TestTheProbeStreamEndsWithOneProbeAfterItsTransaction(t *testing.T) {
	t.Parallel()
	databaseURL := testdb.DatabaseOn(t, serverURL(t), "", "probe_stream_end")
	for i, row := range []struct {
		name          string
		granted       bool
		cancelled     bool
		successor     bool
		closeTerminal bool
	}{
		{name: "released_as_the_probe_timed_out"},
		{name: "ended_as_the_first_probe_was_granted", granted: true},
		{name: "a_later_transaction_holds_the_lock", successor: true},
		{name: "the_terminal_rollback_fails", closeTerminal: true},
		{name: "cancelled_after_the_probe_timed_out", cancelled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			probeCtx, cancelProbe := context.WithCancel(ctx)
			t.Cleanup(cancelProbe)
			relation := relationInfo{Name: fmt.Sprintf("stream_probe_%d", i), Kind: "r"}
			holder, err := pgx.Connect(ctx, databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { holder.Close(ctx) })
			if _, err := holder.Exec(ctx, "create table "+relation.Name+" (id bigint)"); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, "begin"); err != nil {
				t.Fatal(err)
			}
			if !row.granted {
				if _, err := holder.Exec(ctx, "lock table "+relation.Name+" in share mode"); err != nil {
					t.Fatal(err)
				}
			}
			var transaction string
			if err := holder.QueryRow(ctx, "select virtualtransaction from pg_locks where pid = pg_backend_pid() and locktype = 'virtualxid' and granted").Scan(&transaction); err != nil {
				t.Fatal(err)
			}
			statement, _ := holderStatement(holdWrite, relation)
			resume := make(chan struct{})
			tracer := &pauseAfterFirstRollback{statement: statement, closeTerminal: row.closeTerminal, rolledBack: make(chan error, 1), resume: resume}
			config, err := pgx.ParseConfig(databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			config.Tracer = tracer
			conn, err := pgx.ConnectConfig(probeCtx, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close(ctx) })
			p := probes{ctx: probeCtx, relation: relation, run: "stream-end", reader: time.Second, running: map[int32]bool{}}
			ended, done := make(chan struct{}), make(chan struct{})
			// end closes ended before resume, so the paused loop reads the end at its next check.
			end := sync.OnceFunc(func() {
				close(ended)
				close(resume)
			})
			go func() {
				defer close(done)
				p.loop(conn, holdWrite, transactionKey{int32(holder.PgConn().PID()), transaction}, ended)
			}()
			t.Cleanup(func() {
				end()
				testwait.Receive(t, "the probe loop's return", done)
			})
			firstErr := testwait.Receive(t, "the first writer probe's statement and rollback", tracer.rolledBack)
			if row.granted {
				if firstErr != nil {
					t.Fatalf("the first writer probe answered %v without a conflicting holder, want a grant", firstErr)
				}
			} else {
				var pgErr *pgconn.PgError
				if !errors.As(firstErr, &pgErr) || pgErr.Code != lockNotAvailable {
					t.Fatalf("the first writer probe answered %v, want its lock_timeout behind the holder's SHARE", firstErr)
				}
			}
			if _, err := holder.Exec(ctx, "rollback"); err != nil {
				t.Fatal(err)
			}
			if row.successor {
				if _, err := holder.Exec(ctx, "begin; lock table "+relation.Name+" in share mode"); err != nil {
					t.Fatal(err)
				}
			}
			if row.cancelled {
				cancelProbe()
			}
			end()
			testwait.Receive(t, "the probe loop's return", done)
			results := p.results(nil)
			if row.cancelled {
				if len(results) != 1 || p.runs[0].terminal || !results[0].TimedOut || results[0].Err != "" ||
					results[0].Trigger != "granted" || results[0].Transaction != transaction || results[0].LockTimeout != writeBound {
					t.Fatalf("the cancelled stream recorded %+v; want only its original non-terminal timeout against transaction %s", results, transaction)
				}
				return
			}
			if row.granted {
				if len(results) != 1 || p.runs[0].terminal || results[0].TimedOut || results[0].Err != "" ||
					results[0].Trigger != "granted" || results[0].Transaction != transaction || results[0].LockTimeout != writeBound {
					t.Fatalf("the stream recorded %+v; want exactly one non-terminal granted probe naming transaction %s", results, transaction)
				}
				return
			}
			if len(results) != 2 || p.runs[0].terminal || !p.runs[1].terminal {
				t.Fatalf("the stream recorded %+v; want the timed-out probe, then exactly one terminal probe", results)
			}
			first, last := results[0], results[1]
			if !first.TimedOut || first.Err != "" || first.Transaction != transaction || first.LockTimeout != writeBound {
				t.Errorf("the timed-out probe reads %+v; want it kept, timed out at %s against transaction %s", first, writeBound, transaction)
			}
			if last.Trigger != "granted" || last.LockTimeout != writeBound || last.TimedOut != row.successor || (last.Err != "") != row.closeTerminal {
				t.Errorf("the terminal probe reads %+v; want a granted-stream probe under the writer's own %s, timed out %t, failed %t", last, writeBound, row.successor, row.closeTerminal)
			}
			want := transaction
			if row.successor || row.closeTerminal {
				want = ""
			}
			if last.Transaction != want {
				t.Errorf("the terminal probe names transaction %q, want %q: a wait for a later lock, or a failure, belongs to no ended transaction", last.Transaction, want)
			}
			if tracer.closeErr != nil {
				t.Errorf("closing the terminal probe's connection failed: %v", tracer.closeErr)
			}
			if v := (judgement{Probes: results}).writeBound(); v.passed() || len(v.Failures) == 0 {
				t.Error("the write bound passed a stream whose first writer probe timed out")
			}
		})
	}
	t.Run("already_ended", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close(ctx) })
		relation := relationInfo{Name: "stream_probe_ended", Kind: "r"}
		if _, err := conn.Exec(ctx, "create table "+relation.Name+" (id bigint)"); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		close(ended)
		p := probes{ctx: ctx, relation: relation, run: "stream-end", reader: time.Second, running: map[int32]bool{}}
		p.loop(conn, holdWrite, transactionKey{7, "3/19"}, ended)
		results := p.results(nil)
		if len(results) != 0 {
			t.Errorf("a stream whose transaction had ended before its first probe recorded %+v; want no probe", results)
		}
	})
}

// A terminal probe keeps its measurement whatever it found: a grant shows its transaction's
// release and names that transaction, while a wait seen by an observation, a timeout or a failure
// can be a later transaction's doing, so it names none and still fails the write bound.
func TestATerminalProbeNamesItsTransactionOnlyForAGrantWithNoWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                        string
		terminal, waiting, timedOut bool
		failure                     string
		took                        time.Duration
		unattributed, fails         bool
	}{
		{name: "terminal_grant", terminal: true},
		{name: "terminal_timeout", terminal: true, timedOut: true, took: writeBound, unattributed: true, fails: true},
		{name: "terminal_error", terminal: true, failure: "rollback refused", unattributed: true, fails: true},
		{name: "terminal_wait_on_a_later_holder", terminal: true, waiting: true, took: 600 * time.Millisecond, unattributed: true, fails: true},
		{name: "ordinary_timeout_keeps_its_attempt", timedOut: true, took: writeBound, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := probes{}
			p.record(probeRun{result: probeResult{Run: "terminal", Relation: "things", Kind: holdWrite,
				Trigger: "granted", Transaction: "3/19", LockTimeout: writeBound, Took: row.took,
				TimedOut: row.timedOut, Err: row.failure},
				pid: 8, start: at(0), end: at(0).Add(row.took), terminal: row.terminal})
			var polls []observation
			if row.waiting {
				polls = []observation{{Client: at(100), WaitingProbes: []int32{8}}}
			}
			results := p.results(polls)
			if len(results) != 1 {
				t.Fatalf("results = %+v, want one retained measurement", results)
			}
			got := results[0]
			if (got.Transaction == "") != row.unattributed || got.TimedOut != row.timedOut ||
				got.Err != row.failure || got.ObservedWaiting != row.waiting || got.Took != row.took {
				t.Errorf("terminal attribution changed or lost evidence: %+v", got)
			}
			if verdict := (judgement{Probes: results}).writeBound(); verdict.passed() == row.fails {
				t.Errorf("terminal attribution changed the writer verdict: %+v", verdict)
			}
		})
	}
}
