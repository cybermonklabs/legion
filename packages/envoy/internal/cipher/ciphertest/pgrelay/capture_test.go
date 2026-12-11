package pgrelay

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func captureDatabase(t *testing.T) (*Relay, *pgx.Conn, string) {
	t.Helper()
	if testing.Short() {
		t.Fatal("real capture protocol checks do not support -short")
	}
	raw := storetest.DatabaseURL(t)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	// Normalize only storetest's localhost spelling; capture still rejects other DNS names.
	if u.Hostname() == "localhost" {
		host := "127.0.0.1"
		if port := u.Port(); port != "" {
			host = net.JoinHostPort(host, port)
		}
		u.Host = host
	}
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	raw = u.String()
	relay, err := StartCapture(t, raw, strings.TrimPrefix(u.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	through, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), through)
	if err != nil {
		t.Fatal("connect protocol client")
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return relay, conn, through
}

func captureStatement(c Capture, sql string) []Execution {
	var out []Execution
	for _, e := range c.Executions {
		if e.SQL == sql {
			out = append(out, e)
		}
	}
	return out
}

func TestCaptureCachedBindingsAndImmutableSnapshots(t *testing.T) {
	relay, conn, _ := captureDatabase(t)
	ctx := t.Context()
	sql := "select $1::int4 as number,$2::text as text,$3::text as empty,$4::text as absent"
	if _, err := conn.Prepare(ctx, "retained", sql); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rows, err := conn.Query(ctx, "retained", int32(42), "kept", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
			Number      int32
			Text, Empty string
			Absent      *string
		}])
		if err != nil {
			t.Fatal(err)
		}
	}
	snapshot := relay.Snapshot()
	if len(snapshot.Issues) != 0 {
		t.Fatalf("issues: %+v", snapshot.Issues)
	}
	executions := captureStatement(snapshot, sql)
	if len(executions) != 2 {
		t.Fatalf("executions=%d, want 2", len(executions))
	}
	first, second := executions[0], executions[1]
	if second.Transaction <= first.Transaction || second.Ready <= second.End || second.PID == 0 {
		t.Fatal("lost completion/transaction association")
	}
	if len(second.OIDs) != 4 || second.OIDs[0] != 23 || string(second.Parameters[1]) != "kept" ||
		second.Parameters[2] == nil || len(second.Parameters[2]) != 0 || second.Parameters[3] != nil {
		t.Fatalf("binding provenance=%+v", second)
	}
	if second.Seal == "" || second.Seal != second.EvidenceSeal() {
		t.Fatal("completed execution missing valid seal")
	}
	hasParse := false
	for _, f := range snapshot.Frames {
		if f.Seq > first.Ready && f.Seq < second.Ready && f.Direction == "client" && f.Kind == 'P' {
			hasParse = true
		}
	}
	if hasParse {
		t.Fatal("cached proof sent another Parse")
	}
	snapshot.Executions[0].SQL = "changed"
	executions[1].Parameters[1][0] = 'X'
	fresh := captureStatement(relay.Snapshot(), sql)
	if len(fresh) != 2 || string(fresh[1].Parameters[1]) != "kept" {
		t.Fatal("snapshot aliases retained ledger")
	}
}

func TestCaptureUnnamedTextBinaryAndNull(t *testing.T) {
	relay, conn, _ := captureDatabase(t)
	ctx := t.Context()
	sql := "select $1::int4 as number,$2::text as empty,$3::text as absent"
	var number [4]byte
	binary.BigEndian.PutUint32(number[:], 91)
	for _, format := range []int16{0, 1} {
		raw := []byte("91")
		if format == 1 {
			raw = number[:]
		}
		result := conn.PgConn().ExecParams(ctx, sql, [][]byte{raw, {}, nil}, []uint32{23, 25, 25}, []int16{format, 0, 0}, []int16{1, 0, 0}).Read()
		if result.Err != nil {
			t.Fatal(result.Err)
		}
	}
	snapshot := relay.Snapshot()
	if len(snapshot.Issues) != 0 {
		t.Fatalf("issues: %+v", snapshot.Issues)
	}
	es := captureStatement(snapshot, sql)
	if len(es) != 2 {
		t.Fatalf("executions=%d, want 2", len(es))
	}
	for i, e := range es {
		if e.Statement != "" || e.Portal != "" || e.ParameterFormats[0] != int16(i) ||
			e.Parameters[1] == nil || e.Parameters[2] != nil || e.Results[0].Fields[0].Format != 1 {
			t.Fatalf("unnamed provenance=%+v", e)
		}
	}
}

func TestCaptureEmptyPingAndFailedPipeline(t *testing.T) {
	relay, conn, _ := captureDatabase(t)
	ctx := t.Context()
	if _, err := conn.Exec(ctx, ";", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "select 1"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	divZero := "select 1 / x from generate_series(0, 0) x"
	pipe := conn.PgConn().StartPipeline(ctx)
	pipe.SendQueryParams(divZero, nil, nil, nil, nil)
	pipe.SendQueryParams("select 99", nil, nil, nil, nil)
	if err := pipe.Sync(); err != nil {
		t.Fatal(err)
	}
	for {
		res, err := pipe.GetResults()
		if err != nil {
			break
		}
		if res == nil {
			break
		}
		if rr, ok := res.(*pgconn.ResultReader); ok {
			rr.Read()
		}
	}
	_ = pipe.Close()
	snapshot := relay.Snapshot()
	ping := captureStatement(snapshot, ";")
	if len(ping) != 1 || len(ping[0].Results) != 1 || !ping[0].Results[0].Empty || ping[0].Ready == 0 {
		t.Fatalf("empty ping lost its completion: %+v", ping)
	}
	var transaction uint64
	for _, e := range snapshot.Executions {
		if e.SQL == "begin" {
			transaction = e.Transaction
		}
		if (e.SQL == "select 1" || e.SQL == "commit") && e.Transaction != transaction {
			t.Fatalf("transaction ordinal changed before idle ReadyForQuery: got %d want %d", e.Transaction, transaction)
		}
	}
	failed := captureStatement(snapshot, divZero)
	skipped := captureStatement(snapshot, "select 99")
	if len(failed) != 1 || failed[0].ErrorCode != "22012" || len(skipped) != 1 || !skipped[0].Skipped {
		t.Fatalf("failed pipeline did not retain SQLSTATE and skipped execution: failed=%+v skipped=%+v issues=%+v", failed, skipped, snapshot.Issues)
	}
}

func TestCaptureCancellationRetainsOnlyPIDAndSQLState(t *testing.T) {
	relay, conn, through := captureDatabase(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, "select pg_sleep(60)")
		done <- err
	}()
	// A captured Execute precedes forwarding; observe the actual backend on a
	// separate direct connection before sending its cancellation.
	directURL, err := url.Parse(through)
	if err != nil {
		t.Fatal("parse owned database URL")
	}
	directURL.Host = relay.server
	direct, err := pgx.Connect(t.Context(), directURL.String())
	if err != nil {
		t.Fatal("connect owned activity observer")
	}
	defer direct.Close(context.Background())
	testwait.Eventually(t, "the captured backend actively running pg_sleep", func() bool {
		var sleeping bool
		if err := direct.QueryRow(t.Context(), `select coalesce((
			select state='active' and query='select pg_sleep(60)' and wait_event='PgSleep'
			from pg_stat_activity where pid=$1),false)`, conn.PgConn().PID()).Scan(&sleeping); err != nil {
			t.Fatal("read captured backend activity")
		}
		return sleeping
	})
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	if err := conn.PgConn().CancelRequest(t.Context()); err != nil {
		t.Fatal("cancel forwarding")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled statement succeeded")
		}
	case <-deadline.C:
		cancel()
		t.Fatal("cancellation did not finish")
	}
	cancel()
	snapshot := relay.Snapshot()
	es := captureStatement(snapshot, "select pg_sleep(60)")
	if len(es) != 1 || es[0].ErrorCode != "57014" || len(snapshot.Cancellations) != 1 || snapshot.Cancellations[0].PID != conn.PgConn().PID() {
		t.Fatalf("cancellation evidence=%+v", snapshot)
	}
	raw, _ := json.Marshal(snapshot)
	if strings.Contains(string(raw), "SecretKey") || strings.Contains(string(raw), "Password") {
		t.Fatal("authentication secret retained")
	}
	for _, f := range snapshot.Frames {
		if f.Kind == 'p' || f.Kind == 'R' || f.Kind == 'K' {
			t.Fatalf("retained forbidden auth/secret frame %q", f.Kind)
		}
	}
}

func TestCaptureVariableLengthCancellationRetainsOnlyPID(t *testing.T) {
	for _, tc := range []struct {
		name   string
		length int
		want   int
	}{
		{"legacy-key", 16, 1},
		{"five-byte-key", 17, 1},
		{"maximum-key", 268, 1},
		{"short-key", 15, 0},
		{"oversize-key", 269, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			raw := "postgres://test@" + listener.Addr().String() + "/owned?sslmode=disable"
			relay, err := StartCapture(t, raw, "owned")
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			backendRead := make(chan error, 1)
			go func() {
				server, err := listener.Accept()
				if err != nil {
					backendRead <- err
					return
				}
				defer server.Close()
				if err := server.SetDeadline(deadline); err != nil {
					backendRead <- err
					return
				}
				// Cancellation connections close without a protocol response.
				_, err = io.CopyN(io.Discard, server, int64(tc.length))
				backendRead <- err
			}()
			client, err := net.Dial("tcp", relay.Addr())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err := client.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			const pid uint32 = 424242
			secret := strings.Repeat("private-cancel-key", 16)[:tc.length-12]
			packet := make([]byte, tc.length)
			binary.BigEndian.PutUint32(packet, uint32(len(packet)))
			binary.BigEndian.PutUint32(packet[4:], cancelRequestCode)
			binary.BigEndian.PutUint32(packet[8:], pid)
			copy(packet[12:], secret)
			if _, err := client.Write(packet); err != nil {
				t.Fatal(err)
			}
			var answer [1]byte
			if n, err := client.Read(answer[:]); n != 0 || err != io.EOF {
				t.Fatalf("cancellation connection read=%d err=%v, want EOF", n, err)
			}
			select {
			case err := <-backendRead:
				if err != nil {
					t.Fatalf("controlled cancellation backend: %v", err)
				}
			default:
				t.Fatal("cancellation connection closed before the backend read its packet")
			}
			snapshot := relay.Snapshot()
			if len(snapshot.Cancellations) != tc.want {
				t.Fatalf("captured cancellations=%d, want %d", len(snapshot.Cancellations), tc.want)
			}
			if tc.want != 0 && snapshot.Cancellations[0].PID != pid {
				t.Fatalf("cancellation PID=%d, want %d", snapshot.Cancellations[0].PID, pid)
			}
			if len(snapshot.Frames) != 0 || len(snapshot.Executions) != 0 || len(snapshot.Issues) != 0 {
				t.Fatal("cancellation retained protocol payload evidence")
			}
			ledger, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			encodedSecret, _ := json.Marshal([]byte(secret))
			if strings.Contains(string(ledger), secret) || strings.Contains(string(ledger), string(encodedSecret)) {
				t.Fatal("cancellation secret retained in ledger")
			}
		})
	}
}

func TestCaptureRejectsEncryptionAndEffectiveRouteOverrides(t *testing.T) {
	server := startFakeServer(t)
	raw := "postgres://test@" + server.listener.Addr().String() + "/owned?sslmode=disable"
	relay, err := StartCapture(t, raw, "owned")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []uint32{sslRequestCode, gssEncRequestCode} {
		conn, err := net.Dial("tcp", relay.Addr())
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		packet := make([]byte, 8)
		binary.BigEndian.PutUint32(packet, 8)
		binary.BigEndian.PutUint32(packet[4:], code)
		_, _ = conn.Write(packet)
		var answer [1]byte
		n, _ := conn.Read(answer[:])
		conn.Close()
		if n != 0 {
			t.Fatal("capture downgraded encrypted startup")
		}
	}
	for _, suffix := range []string{"&host=127.0.0.2", "&port=1", "&sslmode=prefer", "&SSLMODE=require", "&dbname=other", "&service=other", "&target_session_attrs=read-write"} {
		if _, err := CaptureConfig(raw+suffix, "owned"); err == nil {
			t.Fatalf("route override %q accepted", suffix)
		}
	}
	if _, err := CaptureConfig(strings.Replace(raw, "sslmode=disable", "sslmode=require", 1), "owned"); err == nil {
		t.Fatal("TLS URL accepted")
	}
	if _, err := CaptureConfig("postgres://test@127.0.0.1:5432,127.0.0.2:5432/owned?sslmode=disable", "owned"); err == nil {
		t.Fatal("multi-host URL accepted")
	}
	// Ordinary Start keeps default no-capture behavior (zero SQL retention).
	ordinary := Start(t, server.listener.Addr().String())
	client := dialRelay(t, ordinary)
	client.query(t, "select 1")
	client.answer(t)
	if got := ordinary.Snapshot(); got.Version != 0 || len(got.Executions) != 0 || len(got.Frames) != 0 {
		t.Fatalf("ordinary Start retained capture data: %+v", got)
	}
}

func TestCaptureSimpleQueryMultipleCommands(t *testing.T) {
	relay, conn, _ := captureDatabase(t)
	sql := "select 1 as first; select 2 as second"
	if _, err := conn.Exec(t.Context(), sql, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	snapshot := relay.Snapshot()
	es := captureStatement(snapshot, sql)
	if len(snapshot.Issues) != 0 || len(es) != 1 || len(es[0].Results) != 2 ||
		es[0].Results[0].Fields[0].Name != "first" || es[0].Results[1].Fields[0].Name != "second" {
		t.Fatal("simple-query commands lost association")
	}
}

func nonceWindowFixture() Capture {
	c := Capture{Version: 1, Through: 42}
	for i, sql := range []string{"select 'window_begin'", "select 'window_end'"} {
		start := uint64(10 + 30*i)
		connection := uint64(i + 1)
		pid := uint32(100 + i)
		execution := Execution{
			ID: start, Connection: connection, PID: pid, Transaction: 1,
			Start: start, End: start + 1, Ready: start + 2, Status: 'I',
			SQL: sql, Simple: true, Results: []Result{{Tag: "SELECT 1"}},
		}
		execution.Seal = execution.EvidenceSeal()
		c.Executions = append(c.Executions, execution)
		c.Frames = append(c.Frames,
			Frame{Seq: start, Connection: connection, PID: pid, Direction: "client", Kind: 'Q'},
			Frame{Seq: start + 1, Connection: connection, PID: pid, Direction: "server", Kind: 'C'},
			Frame{Seq: start + 2, Connection: connection, PID: pid, Direction: "server", Kind: 'Z'})
	}
	return c
}

func TestCaptureWindowRejectsTamperedNonceBoundaries(t *testing.T) {
	for delimiter := range 2 {
		for _, field := range []string{"start", "end", "ready", "id"} {
			t.Run(fmt.Sprintf("nonce-%d-%s", delimiter, field), func(t *testing.T) {
				c := nonceWindowFixture()
				e := &c.Executions[delimiter]
				switch field {
				case "start":
					e.Start++
				case "end":
					e.End++
				case "ready":
					e.Ready++
				case "id":
					e.ID++
				}
				if _, err := c.Window("select 'window_begin'", "select 'window_end'"); err == nil {
					t.Fatal("tampered nonce boundary accepted without a matching seal")
				}
			})
		}
		t.Run(fmt.Sprintf("nonce-%d-resealed-wrong-connection", delimiter), func(t *testing.T) {
			c := nonceWindowFixture()
			e := &c.Executions[delimiter]
			e.Connection += 10
			e.Seal = e.EvidenceSeal()
			if _, err := c.Window("select 'window_begin'", "select 'window_end'"); err == nil {
				t.Fatal("nonce seal bypassed its frame association")
			}
		})
		t.Run(fmt.Sprintf("nonce-%d-missing-ready-frame", delimiter), func(t *testing.T) {
			c := nonceWindowFixture()
			ready := c.Executions[delimiter].Ready
			for i, f := range c.Frames {
				if f.Seq == ready {
					c.Frames = append(c.Frames[:i], c.Frames[i+1:]...)
					break
				}
			}
			if _, err := c.Window("select 'window_begin'", "select 'window_end'"); err == nil {
				t.Fatal("nonce without its ReadyForQuery frame accepted")
			}
		})
	}
}

func TestCaptureWindowRetainsStartBoundaryOverlap(t *testing.T) {
	c := nonceWindowFixture()
	background := Execution{
		ID: 2, Connection: 3, PID: 103, Transaction: 1,
		Start: 2, End: 20, Ready: 21, Status: 'I',
		SQL: "select id from enrollments", Simple: true, Results: []Result{{Tag: "SELECT 0"}},
	}
	background.Seal = background.EvidenceSeal()
	c.Executions = append(c.Executions, background)
	c.Frames = append(c.Frames,
		Frame{Seq: 2, Connection: 3, PID: 103, Direction: "client", Kind: 'Q'},
		Frame{Seq: 20, Connection: 3, PID: 103, Direction: "server", Kind: 'C'},
		Frame{Seq: 21, Connection: 3, PID: 103, Direction: "server", Kind: 'Z'})
	sort.Slice(c.Frames, func(i, j int) bool { return c.Frames[i].Seq < c.Frames[j].Seq })
	window, err := c.Window("select 'window_begin'", "select 'window_end'")
	if err != nil || len(window.Executions) != 1 || window.Executions[0].ID != background.ID {
		t.Fatalf("start-straddling execution vanished: err=%v executions=%+v", err, window.Executions)
	}
}

func TestCaptureWindowScopesUnfinishedOperationsToLiveConnections(t *testing.T) {
	for _, closed := range []bool{false, true} {
		c := nonceWindowFixture()
		c.Executions = append(c.Executions, Execution{
			ID: 2, Connection: 3, PID: 103, Start: 2, SQL: "select id from enrollments",
		})
		c.Frames = append(c.Frames, Frame{Seq: 2, Connection: 3, PID: 103, Direction: "client", Kind: 'Q'})
		sort.Slice(c.Frames, func(i, j int) bool { return c.Frames[i].Seq < c.Frames[j].Seq })
		want := 1
		if closed {
			c.ClosedConnections = []ConnectionEnd{{Connection: 3, Seq: 5}}
			want = 0
		}
		window, err := c.Window("select 'window_begin'", "select 'window_end'")
		if err != nil || len(window.Executions) != want {
			t.Fatalf("closed=%v: err=%v executions=%+v, want %d", closed, err, window.Executions, want)
		}
	}
}
