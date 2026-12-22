package testdb

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/store/raises"
)

// faultRig is one proxy test's database: proxied reaches it through CommitFaults' proxy, and
// observer reaches it directly, so the observer counts what committed whatever the proxy did to
// proxied. Both are single connections, so the database is PlainDatabase's, whose URL holds no
// pool key for pgx.Connect to send to the server.
type faultRig struct {
	proxied  *pgx.Conn
	observer *pgx.Conn
}

func newFaultRig(t *testing.T) faultRig {
	t.Helper()
	dsn := PlainDatabase(t, "legion_testdb_faults")
	through, _ := CommitFaults(t, dsn)
	rig := faultRig{proxied: connect(t, through), observer: connect(t, dsn)}
	if _, err := rig.observer.Exec(context.Background(), "create table fault_probe (id int primary key)"); err != nil {
		t.Fatalf("create fault_probe: %v", err)
	}
	return rig
}

// connect is a connection to dsn, closed when the test ends.
func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// begun is a transaction on the proxied connection that has run sql: the statements before a
// COMMIT, which the proxy passes as they are.
func (r faultRig) begun(t *testing.T, sql string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := r.proxied.Begin(ctx)
	if err != nil {
		t.Fatalf("begin through the proxy: %v", err)
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatalf("%s through the proxy: %v", sql, err)
	}
	return tx
}

// probes is how many rows of fault_probe the observer reads.
func (r faultRig) probes(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.observer.QueryRow(context.Background(), "select count(*) from fault_probe").Scan(&n); err != nil {
		t.Fatalf("count fault_probe: %v", err)
	}
	return n
}

func TestAnUnarmedProxyPassesACommit(t *testing.T) {
	r := newFaultRig(t)
	if err := r.begun(t, "insert into fault_probe values (1)").Commit(context.Background()); err != nil {
		t.Fatalf("Commit through an unarmed proxy: %v", err)
	}
	if got := r.probes(t); got != 1 {
		t.Fatalf("the observer counts %d rows after the commit, want 1", got)
	}
}

// A pool DialThrough configures names the database it reaches, so what a process keys by that
// name, the book of the database's raised messages (raises.BookOf), is the direct pool's book, and
// its connections reach the database through the proxy: while the proxy refuses, it connects to
// nothing, and once the proxy passes again, it does. The control is a pool opened from the proxy's
// URL itself, which names the proxy's address and so keys a book of its own.
func TestAPoolDialedThroughTheProxyNamesTheDatabaseItReaches(t *testing.T) {
	dsn := PlainDatabase(t, "legion_testdb_dial")
	through, fault := CommitFaults(t, dsn)
	open := func(dsn, proxied string) *pgxpool.Pool {
		t.Helper()
		config, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("pgx refuses the database URL")
		}
		if proxied != "" {
			DialThrough(t, &config.ConnConfig.Config, proxied)
		}
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			t.Fatalf("open a pool: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	direct, dialed, named := open(dsn, ""), open(dsn, through), open(through, "")
	if raises.BookOf(named) == raises.BookOf(direct) {
		t.Fatal("a pool opened from the proxy's URL keys the direct pool's book: this check cannot tell a pool that names the proxy from one that names the database")
	}
	if raises.BookOf(dialed) != raises.BookOf(direct) {
		t.Fatal("the pool dialed through the proxy keys a book of its own, want the direct pool's: it names the proxy, not the database")
	}
	ping := func(pool *pgxpool.Pool) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return pool.Ping(ctx)
	}
	fault.Refuse(true)
	if err := ping(dialed); err == nil {
		t.Fatal("the pool dialed through a refusing proxy connected: its connections do not go through the proxy")
	}
	if err := ping(direct); err != nil {
		t.Fatalf("the direct pool while the proxy refuses: %v", err)
	}
	fault.Refuse(false)
	if err := ping(dialed); err != nil {
		t.Fatalf("the pool dialed through the proxy once it passes again: %v", err)
	}
}

// fatalRecorder is t with Fatalf recorded and the goroutine ended, as t.Fatalf does.
type fatalRecorder struct {
	testing.TB
	message string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
