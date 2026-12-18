package pgrelay

import (
	"context"
	"encoding/binary"
	"errors"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayDatabase is a database of its own on the server BROKER_TEST_DATABASE_URL names, a relay to
// it, and the URL through the relay.
func relayDatabase(t *testing.T, prefix string) (dsn, through string, relay *Relay) {
	t.Helper()
	raw := os.Getenv("BROKER_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required for the actual PostgreSQL protocol proof")
	}
	dsn = testdb.DatabaseOn(t, raw, "", prefix)
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	relay = Start(t, server.Host)
	through, err = relay.URL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return dsn, through, relay
}

func connect(t *testing.T, ctx context.Context, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// backendGone answers whether no session of pid is left, read on admin, a connection that does not
// pass through the relay.
func backendGone(t *testing.T, ctx context.Context, admin *pgx.Conn, pid uint32) bool {
	t.Helper()
	var n int
	if err := admin.QueryRow(ctx, "select count(*) from pg_stat_activity where pid = $1", int32(pid)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 0
}

// TestTheRelayRecordsEachStatementOfATransaction drives a real backend through the relay with both
// protocols, pgx's cached and described statements and a scroll cursor, and reads back each
// statement's text, tag, rows and their bytes, result formats and the transaction status after it,
// the transaction they make, and the backend that ran them; no parameter value reaches the record.
func TestTheRelayRecordsEachStatementOfATransaction(t *testing.T) {
	t.Parallel()
	_, through, relay := relayDatabase(t, "broker_relay_statements")
	ctx := testwait.Context(t)
	relay.KeepRowHeads(16)
	conn := connect(t, ctx, through)
	pid := conn.PgConn().PID()
	const parameter = "relay-parameter-value-that-must-not-be-recorded"
	var echoed string
	if err := conn.QueryRow(ctx, "select $1::text", parameter).Scan(&echoed); err != nil || echoed != parameter {
		t.Fatalf("autocommit select = %q, %v", echoed, err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "declare relay_c scroll cursor without hold for select g, repeat('x', $1::int) from generate_series(1, 5) g", pgx.QueryExecModeDescribeExec, 1000); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, "fetch forward 3 from relay_c", pgx.QueryExecModeDescribeExec, pgx.QueryResultFormats{pgx.BinaryFormatCode})
	if err != nil {
		t.Fatal(err)
	}
	fetched := 0
	for rows.Next() {
		fetched++
	}
	rows.Close()
	if err := rows.Err(); err != nil || fetched != 3 {
		t.Fatalf("fetch = %d rows, %v", fetched, err)
	}
	if tag, err := tx.Exec(ctx, "move absolute 1 in relay_c"); err != nil || tag.String() != "MOVE 1" {
		t.Fatalf("move = %q, %v", tag, err)
	}
	if _, err := tx.Exec(ctx, "close relay_c"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	statements := relay.Statements()
	var texts []string
	for _, s := range statements {
		if s.PID != pid || s.Conn == 0 {
			t.Errorf("statement %q names connection %d backend %d, want backend %d", s.SQL, s.Conn, s.PID, pid)
		}
		// A row head holds 16 bytes (KeepRowHeads above), so it is searched for the parameter's
		// start; the autocommit select's own answer echoes the parameter.
		if strings.Contains(s.SQL, parameter) ||
			(s.SQL != "select $1::text" && slices.ContainsFunc(s.Heads, func(h []byte) bool { return strings.Contains(string(h), parameter[:10]) })) {
			t.Errorf("a parameter value reached the record of %q", s.SQL)
		}
		if s.End.Before(s.Start) || s.Ready.Before(s.End) {
			t.Errorf("statement %q has start %s, end %s, ready %s out of order", s.SQL, s.Start, s.End, s.Ready)
		}
		texts = append(texts, s.SQL)
	}
	want := []string{
		"select $1::text",
		"begin isolation level read committed read only",
		"declare relay_c scroll cursor without hold for select g, repeat('x', $1::int) from generate_series(1, 5) g",
		"fetch forward 3 from relay_c",
		"move absolute 1 in relay_c",
		"close relay_c",
		"commit",
	}
	if !slices.Equal(texts, want) {
		t.Fatalf("the relay recorded the statements\n%q\nwant\n%q", texts, want)
	}
	fetch := statements[3]
	if fetch.Tag != "FETCH 3" || fetch.Rows != 3 || fetch.MaxRow <= 1000 || !slices.Equal(fetch.Formats, []int16{1}) || fetch.Status != 'T' || len(fetch.Heads) != 3 {
		t.Fatalf("the FETCH's record = tag %q, %d rows, largest %d bytes, formats %v, status %q, %d heads; want FETCH 3, 3 rows over 1000 bytes, binary, T, 3 heads",
			fetch.Tag, fetch.Rows, fetch.MaxRow, fetch.Formats, fetch.Status, len(fetch.Heads))
	}
	// The autocommit select answered one DataRow and the FETCH the three after it: each statement's
	// Bytes is the sum of its own rows' whole lengths, and a statement with no rows has none.
	seen := relay.DataRows()
	if len(seen) != 4 {
		t.Fatalf("the relay recorded %d DataRows, want the select's one and the FETCH's three", len(seen))
	}
	if fetchBytes := seen[1].Bytes + seen[2].Bytes + seen[3].Bytes; fetch.Bytes != fetchBytes || fetch.Bytes < 3*1000 || statements[0].Bytes != seen[0].Bytes || statements[4].Bytes != 0 {
		t.Fatalf("the FETCH answered %d bytes, the select %d and the move %d; want the FETCH's rows' %d, over 3000, the select's row's %d and none",
			fetch.Bytes, statements[0].Bytes, statements[4].Bytes, fetchBytes, seen[0].Bytes)
	}
	if statements[0].Status != 'I' || statements[4].Tag != "MOVE 1" || statements[6].Tag != "COMMIT" || statements[6].Status != 'I' {
		t.Fatalf("the autocommit select and the commit end with %q and %q/%q, the move with %q", statements[0].Status, statements[6].Tag, statements[6].Status, statements[4].Tag)
	}
	transactions := relay.Transactions()
	if len(transactions) != 1 {
		t.Fatalf("the relay recorded %d transactions, want the one explicit transaction", len(transactions))
	}
	got := transactions[0]
	if got.PID != pid || len(got.Statements) != 6 || got.Statements[0].SQL != want[1] || got.End.IsZero() || got.End.Before(got.Begin) {
		var sqls []string
		for _, s := range got.Statements {
			sqls = append(sqls, s.SQL)
		}
		t.Fatalf("the transaction = backend %d, statements %q, begin %s end %s", got.PID, sqls, got.Begin, got.End)
	}
	if conns := relay.Connections(); len(conns) != 1 || conns[0].PID != pid || conns[0].Cancel {
		t.Fatalf("the relay recorded the connections %+v, want one session of backend %d", conns, pid)
	}
}

// TestTheRelayKeepsParametersOnlyOfTheStatementsATestNames binds a version and a NULL through the
// relay with KeepParameters naming their insert: the insert's record holds both values with their
// formats, and another statement on the same connection keeps none of its own.
func TestTheRelayKeepsParametersOnlyOfTheStatementsATestNames(t *testing.T) {
	t.Parallel()
	_, through, relay := relayDatabase(t, "broker_relay_parameters")
	ctx := testwait.Context(t)
	relay.KeepParameters(func(sql string) bool { return strings.Contains(sql, "insert into relay_versions") })
	conn := connect(t, ctx, through)
	if _, err := conn.Exec(ctx, "create table relay_versions (version bigint, name text)"); err != nil {
		t.Fatal(err)
	}
	const version int64 = 20261206000001
	if _, err := conn.Exec(ctx, "insert into relay_versions (version, name) values ($1::bigint, $2)", version, nil); err != nil {
		t.Fatal(err)
	}
	const parameter = "relay-parameter-value-that-must-not-be-recorded"
	var echoed string
	if err := conn.QueryRow(ctx, "select $1::text", parameter).Scan(&echoed); err != nil || echoed != parameter {
		t.Fatalf("select = %q, %v", echoed, err)
	}
	var insert, other []Parameter
	found := 0
	for _, s := range relay.Statements() {
		switch s.SQL {
		case "insert into relay_versions (version, name) values ($1::bigint, $2)":
			insert, found = s.Parameters, found+1
		case "select $1::text":
			other, found = s.Parameters, found+1
		}
	}
	if found != 2 {
		t.Fatalf("the relay recorded %d of the insert and the select", found)
	}
	if len(insert) != 2 || insert[1].Value != nil {
		t.Fatalf("the insert's parameters = %+v, want the version and a NULL", insert)
	}
	first := insert[0]
	binaryVersion := first.Format == 1 && len(first.Value) == 8 && int64(binary.BigEndian.Uint64(first.Value)) == version
	textVersion := first.Format == 0 && string(first.Value) == strconv.FormatInt(version, 10)
	if !binaryVersion && !textVersion {
		t.Fatalf("the insert's first parameter = format %d value %x, want version %d", first.Format, first.Value, version)
	}
	if other != nil {
		t.Fatalf("a statement KeepParameters did not name kept its parameters: %+v", other)
	}
}

// TestASteeredFaultIsAnErrorThatKeepsTheConnectionUsable answers a FETCH with the relay's error
// after one of its rows: the client reads the relay's SQLSTATE, not an end of rows, its transaction
// is failed, its ROLLBACK reaches the server, and the same backend answers the next statement.
func TestASteeredFaultIsAnErrorThatKeepsTheConnectionUsable(t *testing.T) {
	t.Parallel()
	_, through, relay := relayDatabase(t, "broker_relay_fault")
	ctx := testwait.Context(t)
	conn := connect(t, ctx, through)
	pid := conn.PgConn().PID()
	stop := relay.Steer(func(s StatementStart) Steering {
		if strings.HasPrefix(s.SQL, "fetch forward") {
			return Steering{Fail: &Fault{Rows: 1, Message: "pgrelay test fault"}}
		}
		return Steering{}
	})
	defer stop()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "declare relay_f scroll cursor for select g from generate_series(1, 10) g"); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, "fetch forward 5 from relay_f", pgx.QueryExecModeDescribeExec)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for rows.Next() {
		seen++
	}
	rows.Close()
	var pgErr *pgconn.PgError
	if err := rows.Err(); !errors.As(err, &pgErr) || pgErr.Code != FaultCode || seen != 1 {
		t.Fatalf("the steered FETCH gave %d rows and %v; want 1 row and SQLSTATE %s", seen, rows.Err(), FaultCode)
	}
	if conn.PgConn().TxStatus() != 'E' {
		t.Fatalf("the client's transaction status after the fault = %q, want E", conn.PgConn().TxStatus())
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("the rollback after the fault: %v", err)
	}
	var after uint32
	if err := conn.QueryRow(ctx, "select pg_backend_pid()").Scan(&after); err != nil || after != pid || conn.PgConn().TxStatus() != 'I' {
		t.Fatalf("the backend after the fault = %d, %v, status %q; want backend %d idle", after, err, conn.PgConn().TxStatus(), pid)
	}
	steered := relay.Steered()
	if len(steered) != 1 || steered[0].Steered != ActionFail || steered[0].Code != FaultCode || steered[0].Status != 'T' {
		t.Fatalf("the relay recorded the steered statements %+v, want the one failed FETCH, its server status T", steered)
	}
}

// TestAHeldStatementReachesTheServerOnlyOnItsRelease holds a statement at the relay: the backend
// stays idle until the hold is released, and the statement then runs and answers.
func TestAHeldStatementReachesTheServerOnlyOnItsRelease(t *testing.T) {
	t.Parallel()
	dsn, through, relay := relayDatabase(t, "broker_relay_hold")
	ctx := testwait.Context(t)
	admin := connect(t, ctx, dsn)
	conn := connect(t, ctx, through)
	pid := conn.PgConn().PID()
	release := make(chan struct{})
	reached := make(chan struct{}, 1)
	stop := relay.Steer(func(s StatementStart) Steering {
		if s.SQL == "select 'held'::text" {
			reached <- struct{}{}
			return Steering{Hold: release}
		}
		return Steering{}
	})
	defer stop()
	answered := make(chan error, 1)
	go func() {
		var got string
		// The simple protocol sends the statement as one Query, so the held message is all the
		// backend would see. An extended-protocol Parse ahead of a held Execute would already mark
		// the backend active with the statement's text.
		err := conn.QueryRow(ctx, "select 'held'::text", pgx.QueryExecModeSimpleProtocol).Scan(&got)
		if err == nil && got != "held" {
			err = errors.New("the held statement answered " + got)
		}
		answered <- err
	}()
	testwait.Receive(t, "the held statement to reach the relay", reached)
	var state, query string
	if err := admin.QueryRow(ctx, "select state, query from pg_stat_activity where pid = $1", int32(pid)).Scan(&state, &query); err != nil {
		t.Fatal(err)
	}
	if state != "idle" || query == "select 'held'::text" {
		t.Fatalf("the backend while its statement is held is %q running %q; want idle, the statement not reached", state, query)
	}
	select {
	case err := <-answered:
		t.Fatalf("the held statement answered before its release: %v", err)
	default:
	}
	close(release)
	if err := testwait.Receive(t, "the released statement's answer", answered); err != nil {
		t.Fatal(err)
	}
	if held := relay.Steered(); len(held) != 1 || held[0].Steered != ActionHold || held[0].Tag != "SELECT 1" {
		t.Fatalf("the relay recorded the steered statements %+v, want the one held select", held)
	}
}

// TestARewriteChangesOnlyItsStatementsAnswer rewrites the DataRow of one statement's answer with
// DataRowColumns and EncodeDataRow; the same statement run again is answered unchanged.
func TestARewriteChangesOnlyItsStatementsAnswer(t *testing.T) {
	t.Parallel()
	_, through, relay := relayDatabase(t, "broker_relay_rewrite")
	ctx := testwait.Context(t)
	conn := connect(t, ctx, through)
	once := make(chan struct{}, 1)
	once <- struct{}{}
	stop := relay.Steer(func(s StatementStart) Steering {
		if s.SQL != "select 'abc'::text, null::text" {
			return Steering{}
		}
		select {
		case <-once:
		default:
			return Steering{}
		}
		return Steering{Rewrite: func(kind byte, payload []byte) (byte, []byte, bool) {
			if kind != 'D' {
				return kind, payload, false
			}
			cols, err := DataRowColumns(payload)
			if err != nil || len(cols) != 2 || cols[1] != nil {
				t.Errorf("the DataRow's columns = %q, %v", cols, err)
				return kind, payload, false
			}
			return kind, EncodeDataRow([][]byte{[]byte("abd"), nil}), false
		}}
	})
	defer stop()
	read := func() string {
		t.Helper()
		var text string
		var null *string
		if err := conn.QueryRow(ctx, "select 'abc'::text, null::text", pgx.QueryExecModeSimpleProtocol).Scan(&text, &null); err != nil || null != nil {
			t.Fatalf("select = %q, %v, %v", text, null, err)
		}
		return text
	}
	if first, second := read(), read(); first != "abd" || second != "abc" {
		t.Fatalf("the rewritten answer was %q and the next one %q; want abd, then abc unchanged", first, second)
	}
}

// TestEachLossEndsItsBackendItsOwnWay loses a client three ways and reads each backend's end on a
// connection that does not pass through the relay: a close before a statement ends an idle
// backend at once; a close once the answer of a statement starts ends the backend running it; and
// a client lost without a close leaves its backend until the transaction's own idle bound, which
// the server's clock measures from the moment the backend went idle in its transaction.
func TestEachLossEndsItsBackendItsOwnWay(t *testing.T) {
	t.Parallel()
	dsn, through, relay := relayDatabase(t, "broker_relay_loss")
	ctx := testwait.Context(t)
	admin := connect(t, ctx, dsn)
	for _, row := range []struct {
		name  string
		loss  Loss
		bound string
	}{
		{"before", LoseBeforeSend, "0"},
		{"after", LoseAfterSend, "0"},
		{"silently", LoseSilently, "2s"},
	} {
		conn := connect(t, ctx, through)
		pid := conn.PgConn().PID()
		marker := "fetch forward 4 from relay_l_" + row.name
		stop := relay.Steer(func(s StatementStart) Steering {
			if s.PID == pid && s.SQL == marker {
				return Steering{Lose: row.loss}
			}
			return Steering{}
		})
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "select set_config('idle_in_transaction_session_timeout', '"+row.bound+"', true)"); err != nil {
			t.Fatal(err)
		}
		declare := "declare relay_l_" + row.name + " scroll cursor for select repeat('y', 1000000) from generate_series(1, 64)"
		if _, err := tx.Exec(ctx, declare); err != nil {
			t.Fatal(err)
		}
		// The silent row waits until the backend is idle in its transaction with the DECLARE as its
		// query, and keeps that state's state_change: the origin of the backend's native idle
		// interval. The relay withholds the FETCH that follows, so it does not reset that interval.
		var idleSince time.Time
		if row.loss == LoseSilently {
			type activity struct {
				State, Query string
				Since        time.Time
			}
			idle := testwait.Until(t, row.name+": the backend idle in its transaction after its DECLARE", func() (activity, bool) {
				var a activity
				if err := admin.QueryRow(ctx, "select state, query, state_change from pg_stat_activity where pid = $1", int32(pid)).Scan(&a.State, &a.Query, &a.Since); err != nil {
					t.Fatal(err)
				}
				return a, a.State == "idle in transaction" && a.Query == declare
			})
			idleSince = idle.Since
		}
		lost := time.Now()
		if _, err := tx.Exec(ctx, marker); err == nil {
			t.Fatalf("%s: the statement whose client was lost answered", row.name)
		}
		stop()
		// The elapsed time is read once the probe has answered, so it covers the probe.
		gone := testwait.Until(t, row.name+": the backend of the lost client to end", func() (time.Duration, bool) {
			ended := backendGone(t, ctx, admin, pid)
			return time.Since(lost), ended
		})
		switch row.loss {
		case LoseSilently:
			// The server's clock, read after the probe found no session of pid, witnesses the
			// observed absence, not the instant the backend exited: it is at or past that exit,
			// so the span from state_change is never shorter than the time the backend stayed idle.
			var observed time.Time
			if err := admin.QueryRow(ctx, "select clock_timestamp()").Scan(&observed); err != nil {
				t.Fatal(err)
			}
			if idle := observed.Sub(idleSince); idle < 2*time.Second {
				t.Fatalf("the silently lost client's backend was gone %s after it went idle in its transaction, before its 2-second idle bound", idle)
			}
		default:
			if gone > 10*time.Second {
				t.Fatalf("%s: the closed client's backend ended only after %s", row.name, gone)
			}
		}
		steered := relay.Steered()
		if len(steered) == 0 {
			t.Fatalf("%s: the relay recorded no steered statement", row.name)
		}
		if last := steered[len(steered)-1]; last.PID != pid || last.SQL != marker {
			t.Fatalf("%s: the last steered statement is %q on backend %d", row.name, last.SQL, last.PID)
		}
	}
}

// TestACancelRequestIsRecordedWithItsBackend sends a cancel request through the relay while a
// statement runs, on a connection of its own for each sender: pgx's own CancelRequest, and the
// relay's Cancel, which takes the backend's secret from the BackendKeyData the server sent. Each
// time the relay records the backend the request names, and the server cancels the statement with
// SQLSTATE 57014, which it does only for the secret it holds for that backend.
func TestACancelRequestIsRecordedWithItsBackend(t *testing.T) {
	t.Parallel()
	_, through, relay := relayDatabase(t, "broker_relay_cancel")
	ctx := testwait.Context(t)
	for i, sender := range []struct {
		name, query string
		cancel      func(context.Context, *pgx.Conn) error
	}{
		{"pgx's CancelRequest", "select pg_sleep(30) as pgx_cancel", func(ctx context.Context, conn *pgx.Conn) error {
			return conn.PgConn().CancelRequest(ctx)
		}},
		{"the relay's Cancel", "select pg_sleep(30) as relay_cancel", func(ctx context.Context, conn *pgx.Conn) error {
			return relay.Cancel(ctx, conn.PgConn().PID())
		}},
	} {
		conn := connect(t, ctx, through)
		pid := conn.PgConn().PID()
		done := make(chan error, 1)
		go func() {
			_, err := conn.Exec(ctx, sender.query)
			done <- err
		}()
		testwait.Until(t, sender.name+": the sleep to reach the relay", func() (bool, bool) {
			sent := slices.ContainsFunc(relay.Statements(), func(s Statement) bool { return s.PID == pid && s.SQL == sender.query })
			return sent, sent
		})
		cancel, stop := context.WithTimeout(ctx, 10*time.Second)
		if err := sender.cancel(cancel, conn); err != nil {
			stop()
			t.Fatalf("%s: %v", sender.name, err)
		}
		stop()
		var pgErr *pgconn.PgError
		if err := testwait.Receive(t, sender.name+": the cancelled sleep", done); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
			t.Fatalf("%s: the cancelled statement = %v, want SQLSTATE 57014", sender.name, err)
		}
		if cancels := relay.Cancels(); len(cancels) != i+1 || cancels[i].PID != pid {
			t.Fatalf("%s: the relay recorded the cancel requests %+v, want request %d naming backend %d", sender.name, cancels, i+1, pid)
		}
	}
}

// TestAnAnswerHoldBlocksTheBackendAndForwardsANativeCancel holds a large FETCH's answer at the
// relay until the backend blocks in ClientWrite, sends a real CancelRequest through the relay, and
// then releases the answer. PostgreSQL's cancel is best effort (protocol 54.2.8): a FETCH whose
// rows the portal already produced may complete, or it may end in 57014. Either is valid here;
// the test proves the hold, the forwarded cancel, the drained answer, a confirmed ROLLBACK and an
// idle, reusable backend.
func TestAnAnswerHoldBlocksTheBackendAndForwardsANativeCancel(t *testing.T) {
	t.Parallel()
	dsn, through, relay := relayDatabase(t, "broker_relay_backpressure")
	ctx := testwait.Context(t)
	admin := connect(t, ctx, dsn)
	conn := connect(t, ctx, through)
	pid := conn.PgConn().PID()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	// 64 rows of 1 MiB exceed the socket and relay buffering, so the held answer blocks the backend.
	if _, err := tx.Exec(ctx, "declare relay_pressure scroll cursor for select repeat('x', 1048576) from generate_series(1,64)"); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	stop := relay.Steer(func(s StatementStart) Steering {
		if s.PID == pid && s.SQL == "fetch forward 64 from relay_pressure" {
			return Steering{HoldAnswer: release}
		}
		return Steering{}
	})
	defer stop()
	done := make(chan error, 1)
	go func() {
		rows, err := tx.Query(ctx, "fetch forward 64 from relay_pressure", pgx.QueryExecModeDescribeExec)
		if err == nil {
			for rows.Next() {
			}
			rows.Close()
			err = rows.Err()
		}
		done <- err
	}()
	testwait.Until(t, "the actual FETCH blocked in ClientWrite", func() (string, bool) {
		var state, wait, query string
		if err := admin.QueryRow(ctx, "select state,coalesce(wait_event,''),query from pg_stat_activity where pid=$1", int32(pid)).Scan(&state, &wait, &query); err != nil {
			t.Fatal(err)
		}
		return state + "/" + wait, state == "active" && wait == "ClientWrite" && query == "fetch forward 64 from relay_pressure"
	})
	cancelled := time.Now()
	cancelCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := relay.Cancel(cancelCtx, pid); err != nil {
		t.Fatal(err)
	}
	forwarded := false
	for _, c := range relay.Cancels() {
		forwarded = forwarded || c.PID == pid && !c.Forwarded.Before(cancelled) && !c.Closed.IsZero()
	}
	if !forwarded {
		t.Fatalf("the relay recorded the cancel requests %+v; want one for backend %d forwarded to the server and closed", relay.Cancels(), pid)
	}
	releaseOnce.Do(func() { close(release) })
	err = testwait.Receive(t, "the held FETCH's drained answer", done)
	var pgErr *pgconn.PgError
	if err != nil && (!errors.As(err, &pgErr) || pgErr.Code != "57014") {
		t.Fatalf("the held FETCH ended with %v; want its completed answer or SQLSTATE 57014", err)
	}
	var fetch Statement
	for _, s := range relay.Statements() {
		if s.PID == pid && s.SQL == "fetch forward 64 from relay_pressure" {
			fetch = s
		}
	}
	if fetch.End.IsZero() || (fetch.Code != "" || !strings.HasPrefix(fetch.Tag, "FETCH")) && fetch.Code != "57014" {
		t.Fatalf("the relay recorded the held FETCH as tag %q, code %q, ended %t; want its whole answer forwarded to an end", fetch.Tag, fetch.Code, !fetch.End.IsZero())
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rolledBack := false
	for _, s := range relay.Statements() {
		rolledBack = rolledBack || s.PID == pid && s.SQL == "rollback" && s.Tag == "ROLLBACK" && s.Code == "" && s.Status == 'I'
	}
	if !rolledBack {
		t.Fatal("the relay recorded no confirmed ROLLBACK, status I, on the cancelled backend")
	}
	var idle bool
	if err := admin.QueryRow(ctx, "select exists(select from pg_stat_activity where pid = $1 and state = 'idle' and xact_start is null)", int32(pid)).Scan(&idle); err != nil || !idle {
		t.Fatalf("backend %d after the confirmed rollback is not idle outside a transaction: %v", pid, err)
	}
	var after uint32
	if err := conn.QueryRow(ctx, "select pg_backend_pid()").Scan(&after); err != nil || after != pid {
		t.Fatalf("confirmed rollback did not preserve backend %d: %d, %v", pid, after, err)
	}
}
