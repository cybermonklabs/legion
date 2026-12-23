package testdb

import (
	"context"
	"fmt"
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5"
)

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

func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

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

type fatalRecorder struct {
	testing.TB
	message string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
