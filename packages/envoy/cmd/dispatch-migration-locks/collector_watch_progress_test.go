package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestProbeStartupDoesNotDelayLiveHolderRelease(t *testing.T) {
	c, target := runtimeTarget(t, "startup_progress", set500+"create index things_progress_kind on things(kind); select pg_sleep(0.1);\n")
	ctx := judgingContext(t)
	blocked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var startupPID int32
	var rawStartup, migrationAfterStartup bool
	var completed time.Time
	options := runOptions{Kind: "startup progress", Relation: target.Catalog.byName["things"],
		Holders: []string{holdRead, holdWrite}, Probes: true, Policy: releaseAfterWait, ReleaseAfter: 100 * time.Millisecond,
		ProbeConnectForTest: func(ctx context.Context, conn *pgx.Conn) error {
			first := false
			once.Do(func() {
				first = true
				startupPID = int32(conn.PgConn().PID())
				close(blocked)
			})
			if !first {
				return nil
			}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		CompletedForTest: func() {
			completed = time.Now()
			unblock()
		},
		ObserveForTest: func(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []int32, dropped uint32) (observation, error) {
			sample, err := observe(ctx, conn, scope, probes, dropped)
			select {
			case <-blocked:
				for _, backend := range sample.Backends {
					rawStartup = rawStartup || backend.PID == startupPID
				}
				for _, lock := range sample.Locks {
					migrationAfterStartup = migrationAfterStartup || lock.PID != startupPID && lock.Relation == target.Catalog.byName["things"].OID && lock.Mode == "ShareLock" && lock.Granted
				}
			default:
			}
			return sample, err
		},
	}
	run := c.timedRun(ctx, target, options)
	if len(run.Failures) != 0 || len(run.Children) != 1 || run.Children[0].Exit != 0 {
		t.Fatalf("blocked startup prevented live progress: failures=%v children=%+v", run.Failures, run.Children)
	}
	if !rawStartup || !migrationAfterStartup {
		t.Fatalf("startup/control path not observed: raw startup=%t later applying SHARE=%t", rawStartup, migrationAfterStartup)
	}
	for _, read := range run.Reads {
		for _, row := range read.applyingRows() {
			if row.Row.PID == startupPID {
				t.Fatal("live startup supplied an applying row")
			}
		}
	}
	for _, kind := range []string{holdRead, holdWrite} {
		if !slices.ContainsFunc(run.Probes, func(p probeResult) bool {
			return p.Trigger == "queued" && p.Kind == kind && p.Err == "" && !p.TimedOut && p.Incarnation.Child == run.Children[0].Application
		}) {
			t.Errorf("the %s queued stream did not retain its sole owner's result: %+v", kind, run.Probes)
		}
	}
	if !slices.ContainsFunc(run.Probes, func(p probeResult) bool {
		return p.Trigger == "queued" && p.ProbeIdentity.PID != startupPID && !p.Started.IsZero() && p.Started.Before(completed)
	}) {
		t.Fatalf("the ready stream did not start while the other startup remained blocked: %+v", run.Probes)
	}
}
