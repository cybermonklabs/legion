package ompsessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var openingForms = []struct {
	name, text    string
	read, capable bool
}{
	{"OpenRead16", OpenRead16, true, false},
	{"OpenWrite16", OpenWrite16, false, false},
	{"OpenRead17", OpenRead17, true, true},
	{"OpenWrite17", OpenWrite17, false, true},
}

func openingName(sql string) string {
	for _, form := range openingForms {
		if sql == form.text {
			return form.name
		}
	}
	return ""
}

func isOpening(sql string) bool      { return openingName(sql) != "" }
func isReadOpening(sql string) bool  { return sql == OpenRead16 || sql == OpenRead17 }
func isWriteOpening(sql string) bool { return sql == OpenWrite16 || sql == OpenWrite17 }

// openingFor selects the matching control message without changing the Conn's unread cache.
func openingFor(conn *pgx.Conn, read bool) string {
	if parseOpeningVersion(conn.PgConn().ParameterStatus("server_version")) == openingCapable {
		if read {
			return OpenRead17
		}
		return OpenWrite17
	}
	if read {
		return OpenRead16
	}
	return OpenWrite16
}

//nolint:paralleltest // testing.AllocsPerRun sets GOMAXPROCS for the whole process and counts the process's allocations, so a test running beside it would add its allocations to the count.
func TestOpeningVersionParserRefusesWhatItCannotRead(t *testing.T) {
	for _, row := range []struct {
		status string
		want   openingVersion
	}{
		{"16.16", openingLegacy}, {"16.16 (Debian 16.16-1.pgdg13+1)", openingLegacy},
		{"18.6", openingCapable}, {"18.6 (Debian 18.6-1.pgdg12+2)", openingCapable}, {"17.11 vendor", openingCapable},
		{"16beta1", openingLegacy}, {"16rc1", openingLegacy}, {"16devel", openingLegacy},
		{"17beta1", openingCapable}, {"17rc1", openingCapable}, {"17devel", openingCapable},
		{"18beta1", openingCapable}, {"0", openingLegacy}, {"9.6.24", openingLegacy},
		{strconv.Itoa(math.MaxInt), openingCapable},
		{strconv.FormatUint(uint64(math.MaxInt)+1, 10), openingUnread},
		{"18446744073709551616", openingUnread},
		{strings.Repeat("0", 100) + "16rc1", openingLegacy},
		{"00017rc1", openingCapable}, {strings.Repeat("9", 100), openingUnread},
		{"", openingUnread}, {"PostgreSQL 18.6", openingUnread}, {" 18.6", openingUnread},
		{"-17", openingUnread}, {".17", openingUnread},
	} {
		t.Run(row.status, func(t *testing.T) {
			if got := parseOpeningVersion(row.status); got != row.want {
				t.Errorf("parseOpeningVersion(%q) = %d, want %d", row.status, got, row.want)
			}
			var parsed openingVersion
			if allocations := testing.AllocsPerRun(100, func() {
				parsed = parseOpeningVersion(row.status)
			}); allocations != 0 || parsed != row.want {
				t.Errorf("parser allocations=%g result=%d, want zero allocations and %d", allocations, parsed, row.want)
			}
		})
	}
	for _, capture := range []struct {
		file string
		want openingVersion
	}{{"pg16-opening-status.txt", openingLegacy}, {"pg18-opening-status.txt", openingCapable}} {
		body, err := os.ReadFile(filepath.Join("testdata", capture.file))
		if err != nil {
			t.Fatal(err)
		}
		var statuses []string
		for _, line := range strings.Split(string(body), "\n") {
			if line != "" && !strings.HasPrefix(line, "#") {
				statuses = append(statuses, line)
			}
		}
		if len(statuses) != 1 || parseOpeningVersion(statuses[0]) != capture.want {
			t.Fatalf("%s does not hold one matching real startup status: %q", capture.file, statuses)
		}
	}
}

// metadataBackend sends only startup metadata and records Queries on that physical connection.
type metadataBackend struct {
	address           string
	startups, queries atomic.Int32
	queryCounts       []atomic.Int32
	done              chan error
}

func startMetadataBackend(t *testing.T, statuses ...string) *metadataBackend {
	t.Helper()
	dir := testtmp.Dir(t, ".s.PGSQL.5432")
	listener, err := net.Listen("unix", filepath.Join(dir, ".s.PGSQL.5432"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := &metadataBackend{done: make(chan error, len(statuses)), queryCounts: make([]atomic.Int32, len(statuses))}
	server.address, err = socketURL("postgres", "", "postgres", dir, "5432")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer listener.Close()
		for i := 0; i < len(statuses); {
			socket, err := listener.Accept()
			if err != nil {
				server.done <- err
				return
			}
			backend := pgproto3.NewBackend(socket, socket)
			startup, err := backend.ReceiveStartupMessage()
			// pgx sends the CancelRequest of a connection it closes mid-query (asyncClose) through
			// the config's DialFunc, which a test may route here. PostgreSQL reads a CancelRequest on a
			// connection of its own and closes it, so it takes none of the startups this serves.
			if _, cancel := startup.(*pgproto3.CancelRequest); cancel {
				_ = socket.Close()
				continue
			}
			status, n := statuses[i], i
			i++
			go func() {
				var result error
				defer func() {
					_ = socket.Close()
					server.done <- result
				}()
				if err != nil {
					result = err
					return
				}
				server.startups.Add(1)
				backend.Send(&pgproto3.AuthenticationOk{})
				backend.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
				backend.Send(&pgproto3.ParameterStatus{Name: "server_encoding", Value: "UTF8"})
				if status != "" {
					backend.Send(&pgproto3.ParameterStatus{Name: "server_version", Value: status})
				}
				backend.Send(&pgproto3.BackendKeyData{ProcessID: 123, SecretKey: []byte{0, 0, 1, 200}})
				backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				if err := backend.Flush(); err != nil {
					result = err
					return
				}
				for {
					message, err := backend.Receive()
					if err != nil {
						result = err
						return
					}
					switch message.(type) {
					case *pgproto3.Terminate:
						return
					case *pgproto3.Query:
						server.queries.Add(1)
						server.queryCounts[n].Add(1)
						backend.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "XX000", Message: "no Query is allowed"})
						backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
						if err := backend.Flush(); err != nil {
							result = err
							return
						}
					default:
						result = fmt.Errorf("unexpected frontend message %T", message)
						return
					}
				}
			}()
		}
	}()
	return server
}

// Terminate is the barrier: the backend has received everything sent before the holder's close.
func (s *metadataBackend) holdNoSQL(t *testing.T) {
	t.Helper()
	if err := testwait.Receive(t, "startup backend's Terminate", s.done); err != nil {
		t.Fatal(err)
	}
	if s.startups.Load() != 1 || s.queries.Load() != 0 {
		t.Fatalf("refusing physical connection: startups=%d Queries=%d; want one startup and zero Queries", s.startups.Load(), s.queries.Load())
	}
}

func TestOpeningMetadataRefusalSendsNoSQL(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"", "not-a-version"} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			server := startMetadataBackend(t, status)
			conn, err := ConnectURL(ctx, server.address)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(ctx) })
			if conn.openingVersion != openingUnread {
				t.Fatal("a fresh constructor populated the capability cache")
			}
			for _, read := range []bool{true, false} {
				called := false
				err := inTransaction(ctx, conn, read, func(pinned) error { called = true; return nil })
				if err != ErrOpeningMetadata || !errors.Is(err, ErrOpeningMetadata) || called {
					t.Fatalf("metadata refusal = %v, callback %t; want the direct sentinel and no work", err, called)
				}
				if server.startups.Load() != 1 || conn.IsClosed() || conn.openingVersion != openingUnread {
					t.Fatal("the refusal replaced or closed the idle connection, or populated its cache")
				}
				if status != "" && strings.Contains(err.Error(), status) {
					t.Fatal("the refusal echoed arbitrary startup metadata")
				}
			}
			if err := conn.Close(ctx); err != nil {
				t.Fatal(err)
			}
			server.holdNoSQL(t)
		})
	}
}

func TestOpeningMetadataRefusalAfterAReplacementSendsNoSQL(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"", "not-a-version"} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			server := startMetadataBackend(t, "18.6", status)
			conn, err := ConnectURL(ctx, server.address)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(ctx) })
			if got := conn.c.ServerVersion(); got != "18.6" {
				t.Fatalf("first startup server_version = %q, want 18.6", got)
			}
			// The fixture refuses the first opening before COMMIT. inTransaction treats any
			// opening failure as unrepairable and replaces the physical connection for its retry.
			called := false
			err = inTransaction(ctx, conn, true, func(pinned) error { called = true; return nil })
			if err != ErrOpeningMetadata || !errors.Is(err, ErrOpeningMetadata) || called {
				t.Errorf("replacement metadata refusal = %v, callback %t; want the direct sentinel and no work", err, called)
			}
			// The first connection's Terminate, which the client sent as it closed it, before the
			// holder closes the Conn.
			if err := testwait.Receive(t, "the first connection's Terminate", server.done); err != nil {
				t.Error(err)
			}
			if conn.IsClosed() {
				t.Error("the Conn is closed after the replacement, want its new connection open")
			}
			if conn.openingVersion != openingUnread {
				t.Errorf("replacement capability = %d, want unread", conn.openingVersion)
			}
			if got := server.startups.Load(); got != 2 {
				t.Fatalf("startups = %d, want exactly two", got)
			}
			if err := conn.Close(ctx); err != nil {
				t.Error(err)
			}
			if err := testwait.Receive(t, "the replacement's Terminate after the holder's close", server.done); err != nil {
				t.Error(err)
			}
			if got := server.queryCounts[0].Load(); got != 1 {
				t.Errorf("first connection Queries = %d, want its one refused opening", got)
			}
			if got := server.queryCounts[1].Load(); got != 0 {
				t.Errorf("replacement connection Queries = %d, want zero", got)
			}
		})
	}
}

// openingOrderFailure judges a completed opening from the server, not a client tracer or clock.
func openingOrderFailure(text string) string {
	first, rest, ok := strings.Cut(text, ";")
	if !ok || strings.TrimSpace(first) != "SET LOCAL transaction_timeout = 0" {
		return fmt.Sprintf("first SQL statement is %q, want SET LOCAL transaction_timeout = 0", strings.TrimSpace(first))
	}
	begin, _, _ := strings.Cut(strings.TrimSpace(rest), ";")
	if begin != "BEGIN ISOLATION LEVEL READ COMMITTED READ ONLY" && begin != "BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE" {
		return fmt.Sprintf("the stop is followed by %q, want BEGIN with the explicit isolation and access mode", begin)
	}
	return ""
}

// completedOpening finds the completed simple Query immediately before operation's work on the
// named database/backend. The operation's exact work SQL correlates two openings on one backend
// without using elapsed time, application_name before the stop, or a constant as order evidence.
func completedOpening(jsonlog []byte, database string, pid uint32, work string) (string, error) {
	var opening string
	var matched string
	for number, line := range strings.Split(string(jsonlog), "\n") {
		if line == "" {
			continue
		}
		var record logRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return "", fmt.Errorf("log line %d: %w", number+1, err)
		}
		if record.PID == nil || *record.PID != pid || record.Database != database {
			continue
		}
		step, text, ok := logStatement(record)
		if !ok {
			continue
		}
		if step == "statement" && strings.Contains(text, "BEGIN ISOLATION LEVEL READ COMMITTED ") {
			opening = text
		}
		if step == "execute" && text == work {
			if opening == "" {
				return "", fmt.Errorf("backend %d in %s logged work without a completed opening", pid, database)
			}
			matched = opening
		}
	}
	if matched != "" {
		return matched, nil
	}
	return "", fmt.Errorf("backend %d in %s logged no completed work %q", pid, database, work)
}

func readOwnedLog(t *testing.T, server leftServer, mark string) []byte {
	t.Helper()
	var body []byte
	if !envoytestwait.Holds(leftBound, 10*time.Millisecond, func() bool {
		var err error
		body, err = os.ReadFile(server.log)
		return err == nil && strings.HasSuffix(string(body), "\n") && strings.Contains(string(body), mark)
	}) {
		t.Fatalf("owned jsonlog %s has no completed %q", server.log, mark)
	}
	return body
}

func TestTheOpeningRunsTheTimerStopFirst(t *testing.T) {
	t.Parallel()
	server := startLeftServers(t, postgres18)[0]
	holdOpeningOrder(t, server, server.client, OpenRead17, OpenWrite17)
}

// holdOpeningOrder checks the caller's complete expected read and write messages on its loggable
// server and database. This helper changes no server logging setting.
func holdOpeningOrder(t *testing.T, server leftServer, address, expectedRead, expectedWrite string) {
	t.Helper()
	ctx := context.Background()
	seedOwnedSession(t, server)
	for _, operation := range []string{"Read", "Replace"} {
		want := expectedRead
		if operation == "Replace" {
			want = expectedWrite
		}
		trace := &tracer{}
		conn := tracedConn(t, address, trace)
		trace.take()
		pid, database, err := backendReads(ctx, raw(conn), "pg_catalog.current_database()")
		if err != nil {
			t.Fatal(err)
		}
		if database != server.names.database {
			t.Fatalf("order connection reached database %q, want %q", database, server.names.database)
		}
		trace.take()
		if operation == "Read" {
			content, found, err := Read(ctx, conn, podSessionFile)
			if err != nil || !found || string(content) != session {
				t.Fatalf("Read = %q, %t, %v", content, found, err)
			}
		} else if err := Replace(ctx, conn, podSessionFile, int64(len(session)), claudeContent, leftReplacedAt); err != nil {
			t.Fatal(err)
		}
		sent, connects := trace.take()
		count := sentCount(sent, expectedRead) + sentCount(sent, expectedWrite)
		work := slices.IndexFunc(sent, func(s sentTo) bool {
			return s.sql != expectedRead && s.sql != expectedWrite && isWork(s.sql)
		})
		if connects != 0 || work < 0 || count != 1 || len(sent) == 0 || sent[0].sql != want {
			t.Fatalf("%s opened %d connections, sent %d expected openings and work index %d; first message must equal its complete expected opening",
				operation, connects, count, work)
		}
		for _, s := range sent {
			if s.pid != pid || isOpening(s.sql) && s.sql != want {
				t.Fatalf("%s sent a statement on backend %d, want %d, or sent an unexpected canonical opening", operation, s.pid, pid)
			}
		}
		mark := "opening-order-complete-" + database + "-" + operation
		if _, err := raw(conn).Exec(ctx, "SELECT '"+mark+"'"); err != nil {
			t.Fatal(err)
		}
		body := readOwnedLog(t, server, mark)
		text, err := completedOpening(body, server.names.database, pid, sent[work].sql)
		if err != nil {
			t.Fatal(err)
		}
		if failure := openingOrderFailure(text); failure != "" {
			t.Fatalf("%s database=%s backend=%d: %s", operation, server.names.database, pid, failure)
		}
		if text != want {
			t.Fatalf("%s server record is not its complete expected message", operation)
		}
		t.Logf("%s database=%s backend=%d completed %s with timer stop first", operation, server.names.database, pid, shown(text))
	}
}
