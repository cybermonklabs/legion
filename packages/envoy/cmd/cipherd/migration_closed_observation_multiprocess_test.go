//go:build multiprocess

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestClosedMonitorReadsRealLocksAndTheRelayReadsARefusedTry(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	capture, through := closedCapture(t, dsn)
	const app = "closed-monitor-unit"
	owner := connectToBroker(t, runnerDSN(t, through, app))
	other := connectToBroker(t, runnerDSN(t, through, app))
	ctx := testwait.Context(t)
	unlock, err := advisory.Hold(ctx, owner, advisory.MixedMigration())
	if err != nil {
		t.Fatal(err)
	}
	monitor := startClosedMonitor(t, dsn, app)
	var granted bool
	if err := other.QueryRow(ctx, "select pg_try_advisory_lock(8330002)").Scan(&granted); err != nil || granted {
		t.Fatalf("a competing try of the actual held key: granted=%t, err=%v", granted, err)
	}
	if err := unlock(ctx); err != nil {
		t.Fatal(err)
	}
	samples := monitor.finish(t)
	seen := false
	for _, s := range samples {
		if s.Error {
			t.Fatal("the real pg_locks/pg_stat_activity snapshot query failed")
		}
		for _, b := range s.Sessions {
			seen = seen || b.PID == int32(owner.PgConn().PID()) && b.Mixed && !b.MixedWait && !b.Boot && !b.Runner && b.Idle && b.State == "idle"
		}
	}
	if !seen {
		t.Fatalf("no sample attributes the actual granted 8330002 to its idle owner: %+v", samples)
	}
	statements := closedStatements(capture, nil)
	if got := closedRefused(statements, time.Time{}, time.Time{}); got != 1 {
		t.Fatalf("the real refused try was not read from the relay's PostgreSQL answer: got %d; %+v", got, statements)
	}
	wrong := startClosedMonitor(t, dsn, "not-the-tested-application")
	for _, s := range wrong.finish(t) {
		if s.Error || len(s.Sessions) != 0 {
			t.Fatalf("the wrong application must not borrow another application's lock or backend: %+v", s)
		}
	}
}
