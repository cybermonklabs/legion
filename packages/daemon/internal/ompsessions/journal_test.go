package ompsessions

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

const journalTestPath = "/legion/state/claude/legion-bridge/session.jsonl"
const journalFirst = "{\"seq\":1,\"kind\":\"handover\",\"id\":\"one\"}\n"
const journalSecond = "{\"seq\":2,\"kind\":\"take\",\"id\":\"one\"}\n"
const journalThird = "{\"seq\":3,\"kind\":\"handover\",\"id\":\"two\"}\n"

func journalStoreOn(t *testing.T, file string) *JournalStore {
	t.Helper()
	s, err := OpenJournalStore([]string{StorageVariable + "=" + SQLStorage, DSNFileVariable + "=" + file}, journalTestPath)
	if err != nil || s == nil {
		t.Fatalf("OpenJournalStore = %v, %v", s, err)
	}
	return s
}

func journalStored(t *testing.T, s *JournalStore, want string) {
	t.Helper()
	got, err := s.Load(context.Background())
	if err != nil || string(got) != want {
		t.Fatalf("Load = %q, %v; want %q", got, err, want)
	}
}

func TestJournalStoreAppendsAndLoadsInSequenceOrder(t *testing.T) {
	_, file := testdb.DSNFile(t, "legion_journal_test")
	s := journalStoreOn(t, file)
	ctx := context.Background()
	journalStored(t, s, "")
	for _, batch := range []string{journalFirst + journalSecond, journalThird} {
		if err := s.Append(ctx, []byte(batch)); err != nil {
			t.Fatal(err)
		}
	}
	journalStored(t, s, journalFirst+journalSecond+journalThird)
	conn, err := Connect(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	got, ok, err := Read(ctx, conn, journalTestPath)
	if err != nil || !ok || string(got) != journalFirst+journalSecond+journalThird {
		t.Fatalf("session row = %q, %t, %v", got, ok, err)
	}
}

func TestJournalStoreRepeatedBatchIsStoredOnce(t *testing.T) {
	_, file := testdb.DSNFile(t, "legion_journal_repeat_test")
	ctx := context.Background()
	batch := []byte(journalFirst + journalSecond)
	if err := journalStoreOn(t, file).Append(ctx, batch); err != nil {
		t.Fatal(err)
	}
	// A new client has none of the first client's knowledge of the commit.
	s := journalStoreOn(t, file)
	if err := s.Append(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, []byte(journalSecond+journalThird)); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, journalFirst+journalSecond+journalThird)
}

func TestJournalStoreRefusesUnorderedAndConflictingBatches(t *testing.T) {
	_, file := testdb.DSNFile(t, "legion_journal_refusal_test")
	s := journalStoreOn(t, file)
	ctx := context.Background()
	if err := s.Append(ctx, []byte(journalFirst+journalThird)); err != nil {
		t.Fatalf("compaction gaps must be accepted: %v", err)
	}
	for name, batch := range map[string]string{
		"backwards across a held line":    journalThird + journalSecond,
		"backwards above every held line": "{\"seq\":5}\n{\"seq\":4}\n",
		"duplicate sequence":              journalThird + journalThird,
		"changed bytes":                   "{\"seq\":1,\"kind\":\"take\",\"id\":\"one\"}\n",
		"new record below held sequence":  journalSecond,
		"unfinished line":                 "{\"seq\":4}",
		"missing sequence":                "{\"kind\":\"take\"}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := s.Append(ctx, []byte(batch)); err == nil {
				t.Fatal("Append accepted the invalid batch")
			}
			journalStored(t, s, journalFirst+journalThird)
		})
	}
	if err := s.Append(ctx, []byte("{\"seq\":4}\n")); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, journalFirst+journalThird+"{\"seq\":4}\n")
}

func TestJournalStoreReplaceKeepsOnlyItsLinesAndAppendContinues(t *testing.T) {
	_, file := testdb.DSNFile(t, "legion_journal_replace_test")
	s := journalStoreOn(t, file)
	ctx := context.Background()
	if err := s.Append(ctx, []byte(journalFirst+journalSecond+journalThird)); err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(ctx, []byte(journalFirst+journalThird)); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, journalFirst+journalThird)
	s = journalStoreOn(t, file)
	if err := s.Append(ctx, []byte(journalThird)); err != nil {
		t.Fatalf("retry of a kept batch = %v", err)
	}
	if err := s.Append(ctx, []byte("{\"seq\":4}\n")); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, journalFirst+journalThird+"{\"seq\":4}\n")
	if err := s.Replace(ctx, nil); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, "")
	if err := s.Append(ctx, []byte("{\"seq\":9,\"kind\":\"high_water\"}\n")); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, "{\"seq\":9,\"kind\":\"high_water\"}\n")
}

func TestJournalStoreReplaceFailureLeavesEarlierStoreUnchanged(t *testing.T) {
	_, file := testdb.DSNFile(t, "legion_journal_rollback_test")
	s := journalStoreOn(t, file)
	ctx := context.Background()
	if err := s.Append(ctx, []byte(journalFirst+journalSecond)); err != nil {
		t.Fatal(err)
	}
	for name, lines := range map[string]string{
		// JSON takes the invalid UTF-8 string; Postgres refuses the part that holds it, after
		// Replace has emptied the row and deleted its parts inside the transaction.
		"text Postgres cannot store":  journalFirst + "{\"seq\":3,\"text\":\"\xff\"}\n",
		"changed bytes at a held seq": "{\"seq\":2,\"kind\":\"owed\",\"id\":\"one\"}\n",
		"lines out of seq order":      journalSecond + journalFirst,
	} {
		if err := s.Replace(ctx, []byte(lines)); err == nil {
			t.Fatalf("Replace with %s was taken", name)
		}
		journalStored(t, s, journalFirst+journalSecond)
	}
	if err := s.Append(ctx, []byte(journalThird)); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, journalFirst+journalSecond+journalThird)
}

func TestJournalStoreWithoutDatabaseHasNoSinkAndUnreachableIsAnError(t *testing.T) {
	for _, env := range [][]string{nil, {StorageVariable + "=files", DSNFileVariable + "=/missing"}, {StorageVariable + "=" + SQLStorage}} {
		if s, err := OpenJournalStore(env, journalTestPath); s != nil || err != nil {
			t.Fatalf("OpenJournalStore(%v) = %v, %v; want no sink", env, s, err)
		}
	}
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte("postgres://nobody@127.0.0.1:1/absent?sslmode=disable"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := journalStoreOn(t, file)
	if _, err := s.Load(context.Background()); err == nil {
		t.Fatal("Load silently accepted an unreachable store")
	}
	if err := s.Append(context.Background(), []byte(journalFirst)); err == nil {
		t.Fatal("Append silently accepted an unreachable store")
	}
	if _, err := OpenJournalStore([]string{StorageVariable + "=" + SQLStorage, DSNFileVariable + "=" + file}, "relative.jsonl"); err == nil {
		t.Fatal("a relative journal path was accepted")
	}
}

// Another writer moving the row under a store's last known state makes the store's next write a
// refused compare-and-set that writes nothing, and the call after it judges the row read afresh.
func TestJournalStoreRefusesARowThatMovedAndRereadsIt(t *testing.T) {
	_, file := testdb.DSNFile(t, "legion_journal_moved_test")
	s, other := journalStoreOn(t, file), journalStoreOn(t, file)
	ctx := context.Background()
	fourth, fifth := "{\"seq\":4,\"kind\":\"ack\"}\n", "{\"seq\":5,\"kind\":\"owed\"}\n"
	if err := s.Append(ctx, []byte(journalFirst+journalSecond)); err != nil {
		t.Fatal(err)
	}
	if err := other.Append(ctx, []byte(journalThird)); err != nil {
		t.Fatal(err)
	}
	var moved *MovedError
	if err := s.Append(ctx, []byte(fourth)); !errors.As(err, &moved) {
		t.Fatalf("Append over a row another writer moved = %v, want the compare-and-set refused", err)
	}
	journalStored(t, other, journalFirst+journalSecond+journalThird)
	if err := s.Append(ctx, []byte(fourth)); err != nil {
		t.Fatalf("the Append after the refusal = %v, want it judged on the row read again", err)
	}
	journalStored(t, other, journalFirst+journalSecond+journalThird+fourth)
	if err := other.Append(ctx, []byte(fifth)); err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(ctx, []byte(journalThird+fourth)); !errors.As(err, &moved) {
		t.Fatalf("Replace over a row another writer moved = %v, want the compare-and-set refused", err)
	}
	journalStored(t, other, journalFirst+journalSecond+journalThird+fourth+fifth)
	if err := s.Replace(ctx, []byte(journalThird+fourth+fifth)); err != nil {
		t.Fatalf("the Replace after the refusal = %v, want it judged on the row read again", err)
	}
	journalStored(t, other, journalThird+fourth+fifth)
}

// A store whose server takes the connection and never answers it fails the call once the call's
// bound passes, so the bridge takes its journal as unwritable rather than wait on it.
func TestJournalStoreSilentServerFailsWithinTheCallBound(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan net.Conn, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				close(held)
				return
			}
			held <- conn
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		for conn := range held {
			_ = conn.Close()
		}
	})
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte("postgres://nobody@"+listener.Addr().String()+"/absent?sslmode=disable"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(timeout time.Duration) { journalCallTimeout = timeout }(journalCallTimeout)
	journalCallTimeout = 200 * time.Millisecond
	s := journalStoreOn(t, file)
	answered := make(chan error, 1)
	go func() { answered <- s.Append(context.Background(), []byte(journalFirst)) }()
	select {
	case err := <-answered:
		if err == nil {
			t.Fatal("Append to a silent server succeeded")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Append to a silent server had not answered after 30 s")
	}
}

// A store whose server answers the connection and then stalls in the middle of a call's work
// fails that call once the call's bound passes, so the bridge takes its journal as unwritable
// rather than wait on it; the call after the stall ends writes on a new connection.
func TestJournalStoreStalledServerFailsWithinTheCallBound(t *testing.T) {
	dsn, file := testdb.DSNFile(t, "legion_journal_stall_test")
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var stalled atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				upstream, err := net.Dial("tcp", server.Host)
				if err != nil {
					return
				}
				defer upstream.Close()
				go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
				buffer := make([]byte, 32*1024)
				for {
					n, err := client.Read(buffer)
					if err != nil {
						return
					}
					// A stalled server reads what the client sends and never answers it.
					if stalled.Load() {
						continue
					}
					if _, err := upstream.Write(buffer[:n]); err != nil {
						return
					}
				}
			}()
		}
	}()
	defer func() { _ = listener.Close(); <-done }()
	through := *server
	through.Host = listener.Addr().String()
	if err := os.WriteFile(file, []byte(through.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(timeout time.Duration) { journalCallTimeout = timeout }(journalCallTimeout)
	journalCallTimeout = 500 * time.Millisecond
	s := journalStoreOn(t, file)
	if err := s.Append(context.Background(), []byte(journalFirst)); err != nil {
		t.Fatal(err)
	}
	stalled.Store(true)
	for name, call := range map[string]func() error{
		"Append":  func() error { return s.Append(context.Background(), []byte(journalSecond)) },
		"Replace": func() error { return s.Replace(context.Background(), []byte(journalFirst+journalSecond)) },
		"Load":    func() error { _, err := s.Load(context.Background()); return err },
	} {
		answered := make(chan error, 1)
		go func() { answered <- call() }()
		select {
		case err := <-answered:
			if err == nil {
				t.Fatalf("%s through a stalled server succeeded", name)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s through a stalled server had not answered after 30 s", name)
		}
	}
	stalled.Store(false)
	if err := s.Append(context.Background(), []byte(journalSecond)); err != nil {
		t.Fatalf("Append after the stall ended = %v", err)
	}
	journalStored(t, s, journalFirst+journalSecond)
}

func TestJournalStoreDialsTheAgentSocketURL(t *testing.T) {
	dsn, file := testdb.DSNFile(t, "legion_journal_socket_test")
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	dir := testtmp.Dir(t, SocketName)
	listener, err := net.Listen("unix", filepath.Join(dir, SocketName))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				upstream, err := net.Dial("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))))
				if err != nil {
					return
				}
				defer upstream.Close()
				go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
				_, _ = io.Copy(client, upstream)
			}()
		}
	}()
	defer func() { _ = listener.Close(); <-done }()
	// The URL file holds exactly what the launcher writes, which carries no password: the proxy
	// signs in itself. A test server that asks for one takes it from libpq's own variable.
	if cfg.Password != "" {
		t.Setenv("PGPASSWORD", cfg.Password)
	}
	agent := Endpoint{SocketDir: dir, Database: cfg.Database, User: cfg.User}.AgentURL()
	if err := os.WriteFile(file, []byte(agent), 0o600); err != nil {
		t.Fatal(err)
	}
	if conn, err := ConnectURL(context.Background(), agent); err == nil {
		_ = conn.Close(context.Background())
		t.Fatal("pgx dialed the agent spelling unchanged; the fixture proves no conversion")
	}
	s := journalStoreOn(t, file)
	if err := s.Append(context.Background(), []byte(journalFirst)); err != nil {
		t.Fatal(err)
	}
	journalStored(t, s, journalFirst)
}
