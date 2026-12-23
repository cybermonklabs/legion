package api

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The maintenance loop should sweep expired keys once per period across two processes.
// Wait for both runners to arm their next ticks before counting: by then one has swept
// and the other has skipped the same period.
func TestTheMaintenanceLoopSweepsOncePerPeriodAcrossTwoRunners(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	const keySweep = "delete from request_keys"
	var recorders [2]storetest.StatementRecorder
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	timing := maintenanceTickClock{Fake: clocktest.New(start), deadlines: clocktest.New(start)}
	ticks := timing.Fake
	for i, process := range []*store.Store{database, second} {
		pool := storetest.Traced(t, process.Pool, &recorders[i], nil)
		leases := sweepLeases(t, process)
		runSweep(t, func(ctx context.Context) {
			runMaintenanceSweepOn(ctx, timing, pool, MaintenanceSweepInterval, leases)
		})
	}

	const periods = 6
	for period := 1; period <= periods; period++ {
		due := start.Add(time.Duration(period) * MaintenanceSweepInterval)
		ticks.AwaitArmedCountAt(t, fmt.Sprintf("both runners' ticks of period %d", period), due, 2)
		ticks.Set(due)
		ticks.AwaitArmedCountAt(t, fmt.Sprintf("both runners' ticks after period %d", period), due.Add(MaintenanceSweepInterval), 2)
		sweeps := countStatements(recorders[0].Statements(), keySweep) + countStatements(recorders[1].Statements(), keySweep)
		if sweeps != period {
			t.Fatalf("%d sweeps across the two runners after %d periods; want %d", sweeps, period, period)
		}
	}
}

// A pass's deadline falls on the next tick, so don't count it as a runner that rearmed.
// Only the ticker clock moves in this test; each completed pass cancels its own deadline.
type maintenanceTickClock struct {
	*clocktest.Fake
	deadlines *clocktest.Fake
}

func (c maintenanceTickClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.deadlines.WithDeadline(ctx, at)
}

// sweepQueryTrace lets a test move the loop's clock between statements, without moving the
// database clock that measures the age of its fixtures. Only a matched statement is observed.
type sweepQueryTrace struct {
	match func(context.Context, string) bool
	start func(string)
	end   func(string, pgx.TraceQueryEndData)
}

func (tr *sweepQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.TrimSpace(data.SQL)
	if !tr.match(ctx, sql) {
		return ctx
	}
	if tr.start != nil {
		tr.start(sql)
	}
	if tr.end != nil {
		return context.WithValue(ctx, tr, sql)
	}
	return ctx
}

func (tr *sweepQueryTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sql, ok := ctx.Value(tr).(string); ok {
		tr.end(sql, data)
	}
}

// stopAfterSweep lets one leased pass finish even if it overran its tick, then cancels the loop
// instead of letting the next tick change the rows the first pass left.
type stopAfterSweep struct {
	duty.Leases
	stop context.CancelFunc
	used bool
}

func (l *stopAfterSweep) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if l.used {
		l.stop()
		return nil, context.Canceled
	}
	l.used = true
	return l.Leases.Acquire(ctx)
}

func oneTickOfMaintenance(t *testing.T, ticks *clocktest.Fake, pool *store.Pool, leases duty.Leases) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	first := ticks.Now().Add(MaintenanceSweepInterval)
	go func() {
		defer close(done)
		runMaintenanceSweepOn(ctx, ticks, pool, MaintenanceSweepInterval, &stopAfterSweep{Leases: leases, stop: stop})
	}()
	ticks.AwaitArmedAt(t, "the maintenance loop's first tick", first)
	ticks.Set(first)
	testwait.Until(t, "the first maintenance pass to record its period", func() (bool, bool) {
		var recorded bool
		if err := pool.QueryRow(context.Background(), `select exists (select 1 from duty_passes where lease = $1)`, maintenanceLease).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded, recorded
	})
	stop()
	testwait.Receive(t, "the maintenance loop to stop after its first pass", done)
}

const seedExpiredSweepKeys = `
	insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
	select 'alice', 'sweep-' || n, 'digest', 'POST', '/api/v1/issues', now() - interval '2 days'
	from generate_series(1, $1) n`

func TestAMaintenancePassStartsNoSweepStatementAfterItsCutoff(t *testing.T) {
	t.Parallel()
	for _, after := range []string{"delete from request_keys", "delete from dpop_proofs", "from going_requests r", "delete from going_requests"} {
		t.Run(after, func(t *testing.T) {
			t.Parallel()
			_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
			rig := sweepRig{t: t, database: database}
			rig.exec(seedExpiredSweepKeys, 1)
			rig.exec(`insert into dpop_proofs values ('gone', 'https://dispatch.test/', now() - interval '1 hour')`)
			rig.exec(`insert into going_requests (author, project, words, ends_at)
				values ('{"kind":"user","id":"alice"}', 'OPEN', 'answer this', now() - interval '1 second')`)
			// A run past the hour, so the pass reaches the delete of its rows (goRunGone).
			rig.exec(seedGoingRunsPastTheHour, 1)
			record := seedSearchRecords(t, database, seededSearchRecord{callerID: "alice"})[0]
			ageSearchRecord(t, database, record, "91 days")
			ticks := clocktest.New(time.Now())
			var crossed atomic.Bool
			var late []string
			trace := &sweepQueryTrace{
				match: func(_ context.Context, sql string) bool {
					return strings.HasPrefix(sql, "delete from ") || strings.Contains(sql, "from going_requests r") ||
						strings.HasPrefix(sql, "insert into going_events")
				},
				start: func(sql string) {
					if crossed.Load() {
						late = append(late, sql)
					}
				},
				end: func(sql string, data pgx.TraceQueryEndData) {
					if strings.Contains(sql, after) && data.Err == nil && crossed.CompareAndSwap(false, true) {
						ticks.Advance(MaintenanceSweepInterval)
					}
				},
			}
			oneTickOfMaintenance(t, ticks, storetest.Traced(t, database.Pool, trace, nil), sweepLeases(t, database))
			if !crossed.Load() || len(late) != 0 {
				t.Errorf("cutoff crossed=%t; statements started after it: %v", crossed.Load(), late)
			}
			if left := searchRecordsLeft(t, database); len(left) != 1 || left[0] != record {
				t.Errorf("search records after the cutoff: %v, want [%s]", left, record)
			}
		})
	}
}

// The key and proof sweeps delete at most 1,000 rows a statement, each committing on its own, and
// a pass that reaches its cutoff starts no delete after it. The going sweep removes one run a
// transaction (TestTheGoingSweepRemovesOneRunAStatementAndAtMostABatchAPass).
func TestEachSweepDeletesAtMostOneThousandRowsAStatement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ table, seed string }{
		{"request_keys", seedExpiredSweepKeys},
		{"dpop_proofs", `insert into dpop_proofs
			select n::text, 'https://dispatch.test/', now() - interval '1 hour' from generate_series(1, $1) n`},
	} {
		t.Run(test.table, func(t *testing.T) {
			t.Parallel()
			_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
			rig := sweepRig{t: t, database: database}
			rig.exec(test.seed, 2500)
			ticks := clocktest.New(time.Now())
			var batches []int64
			trace := &sweepQueryTrace{
				match: func(_ context.Context, sql string) bool { return strings.HasPrefix(sql, "delete from "+test.table+" ") },
				end: func(_ string, data pgx.TraceQueryEndData) {
					batches = append(batches, data.CommandTag.RowsAffected())
					if len(batches) == 1 {
						ticks.Advance(MaintenanceSweepInterval)
					}
				},
			}
			pool := storetest.Traced(t, database.Pool, trace, nil)
			oneTickOfMaintenance(t, ticks, pool, sweepLeases(t, database))
			if len(batches) != 1 || batches[0] != 1000 {
				t.Errorf("rows deleted per statement in the stopped pass: %v, want [1000]", batches)
			}
			if left := rig.count("select count(*) from " + test.table); left != 1500 {
				t.Errorf("rows left in the database after the cutoff: %d, want 1500", left)
			}
			maintenancePass(context.Background(), pool)
			if len(batches) != 3 || batches[1] != 1000 || batches[2] != 500 {
				t.Errorf("rows deleted per statement across both passes: %v, want [1000 1000 500]", batches)
			}
			if left := rig.count("select count(*) from " + test.table); left != 0 {
				t.Errorf("rows left after the next pass: %d, want 0", left)
			}
		})
	}
}

// seedGoingRunsPastTheHour seeds $1 runs asked two days ago, each ended by its answer, so no run is
// overdue and each is past the hour (goRunsPastTheHour).
const seedGoingRunsPastTheHour = `
	with made as (
		insert into going_requests (author, project, words, created_at, ends_at)
		select '{"kind":"user","id":"alice"}', 'OPEN', 'answer this',
		       now() - interval '2 days', now() - interval '2 days'
		from generate_series(1, $1) returning id
	) insert into going_events (request_id, sequence, name, data) select id, 1, 'end', '{}' from made`

// The going sweep removes the rows of one run a transaction (goRunGone), and each read of the runs
// past the hour answers at most goingGoneBatch of them, so a pass after a backlog removes that many
// runs, one delete of one run each, and leaves the rest to the passes after it.
func TestTheGoingSweepRemovesOneRunAStatementAndAtMostABatchAPass(t *testing.T) {
	t.Parallel()
	_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	rig := sweepRig{t: t, database: database}
	const backlog = goingGoneBatch + 50
	rig.exec(seedGoingRunsPastTheHour, backlog)
	var batches []int64
	trace := &sweepQueryTrace{
		match: func(_ context.Context, sql string) bool { return strings.HasPrefix(sql, "delete from going_requests ") },
		end: func(_ string, data pgx.TraceQueryEndData) {
			batches = append(batches, data.CommandTag.RowsAffected())
		},
	}
	maintenancePass(context.Background(), storetest.Traced(t, database.Pool, trace, nil))
	if len(batches) != goingGoneBatch {
		t.Errorf("the pass ran %d deletes of going_requests, want %d, one a run of its batch", len(batches), goingGoneBatch)
	}
	for index, rows := range batches {
		if rows != 1 {
			t.Errorf("delete %d of going_requests removed %d rows, want the 1 of its run", index+1, rows)
		}
	}
	if left := rig.count("select count(*) from going_requests"); left != backlog-goingGoneBatch {
		t.Errorf("runs left after one pass: %d, want %d", left, backlog-goingGoneBatch)
	}
}
