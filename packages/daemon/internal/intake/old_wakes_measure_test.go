package intake_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type barrierCount struct{ taken, statements atomic.Int64 }

type farConn struct {
	net.Conn
	rtt   time.Duration
	asked atomic.Bool
}

func (c *farConn) Write(p []byte) (int, error) {
	c.asked.Store(true)
	return c.Conn.Write(p)
}

func (c *farConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.asked.Swap(false) {
		time.Sleep(c.rtt)
	}
	return n, err
}

func (c *barrierCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.statements.Add(1)
	if strings.Contains(data.SQL, "legion_take_exclusive(") {
		c.taken.Add(1)
	}
	return ctx
}

func (*barrierCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func measured(t *testing.T, name string, otherwise int) int {
	t.Helper()
	text := os.Getenv(name)
	if text == "" {
		return otherwise
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 0 {
		t.Fatalf("%s=%q is no count", name, text)
	}
	return n
}

func TestMeasureANewWakeBehindOldOnes(t *testing.T) {
	const project, reader = "ACME", "legion-go-ACME-wake-project"
	const own, shared = "notifications.legion.acme.wake", "notifications.legion.wake"
	applied, unknown, giveUps := measured(t, "MEASURE_APPLIED", 1000), measured(t, "MEASURE_UNKNOWN", 1000), measured(t, "MEASURE_GIVE_UPS", 10000)
	ctx := testwait.Context(t)
	hub, admin, stream := ownWakeHub(t, "*", project)
	pool := testpg.ClonePool(t, "legion_intake_measure")
	seedStoppedArchitect(t, pool, project)
	_, session := stoppedArchitectOf(t, project)
	wake := func(id, session string) []byte {
		return wakeEnvelope(id, fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, time.Now().UnixMilli()))
	}
	for i := range max(applied, unknown) {
		if i < applied {
			if _, err := admin.PublishAsync(own, wake(fmt.Sprintf("applied-%d", i), session)); err != nil {
				t.Fatal(err)
			}
		}
		if i < unknown {
			if _, err := admin.PublishAsync(own, wake(fmt.Sprintf("unknown-%d", i), fmt.Sprintf("nobody-%d", i))); err != nil {
				t.Fatal(err)
			}
		}
		if i%500 == 499 {
			<-admin.PublishAsyncComplete()
		}
	}
	select {
	case <-admin.PublishAsyncComplete():
	case <-ctx.Done():
		t.Fatal("the old wakes were not stored")
	}
	if info, err := stream.Info(ctx); err != nil || info.State.Msgs != uint64(applied+unknown) {
		t.Fatalf("the stream holds %+v, %v; want %d old wakes", info, err, applied+unknown)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into processed_events (source, event_id) select 'envoy', 'applied-' || n from generate_series(0, $1::int - 1) n`, []any{applied}},
		{`insert into intake_failures (project, consumer, subject, stream_seq, stored_at, payload, event_source, event_id, first_failed_at, updated_at, deliveries,
			given_up_at, give_up_reason, closed_at, closed_how, closed_by, discarded_at, discarded_by, discard_reason)
			select $2, 'legion-go-' || $2 || '-dispatch', 'notifications.dispatch.issue', n, now(), convert_to(repeat('x', 1000), 'UTF8'), 'dispatch', 'dispatch-' || n, now(), now(), 21,
			now(), 'bound', now(), 'discarded', 'somebody', now(), 'somebody', 'measure' from generate_series(1, $1::int) n`, []any{giveUps, project}},
		{`analyze processed_events`, nil},
		{`analyze intake_failures`, nil},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}

	barriers := &barrierCount{}
	config := pool.Config().Copy()
	config.ConnConfig.Tracer = barriers
	// A test's clone forces generic plans. A daemon runs on PostgreSQL's default.
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = "auto"
	rtt := time.Duration(measured(t, "MEASURE_RTT_US", 0)) * time.Microsecond
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil || rtt == 0 {
			return conn, err
		}
		return &farConn{Conn: conn, rtt: rtt}, nil
	}
	traced, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	var one int
	if err := traced.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatal(err)
	}
	trips := time.Now()
	for range 200 {
		if err := traced.QueryRow(ctx, "select 1").Scan(&one); err != nil {
			t.Fatal(err)
		}
	}
	trip := time.Since(trips) / 200
	commits := time.Now()
	for n := range 200 {
		if _, err := pool.Exec(ctx, "insert into consumer_positions (consumer, stream_seq, stream_time) values ('measure', $1, now()) on conflict (consumer) do update set stream_seq = excluded.stream_seq", n); err != nil {
			t.Fatal(err)
		}
	}
	commit := time.Since(commits) / 200
	var durable string
	if err := pool.QueryRow(ctx, "select 'fsync=' || current_setting('fsync') || ',synchronous_commit=' || current_setting('synchronous_commit')").Scan(&durable); err != nil {
		t.Fatal(err)
	}
	daemon := openWakingDaemon(t, hub, traced, project, false)
	asked := barriers.statements.Load()
	before := barriers.taken.Load()
	started := time.Now()
	daemon.run(t)
	storeWake(t, admin, shared, wake("new-shared", session))
	last := storeWake(t, admin, own, wake("new-own", session))
	took := map[string]time.Duration{}
	for len(took) < 2 {
		for _, id := range []string{"new-shared", "new-own"} {
			if _, seen := took[id]; !seen && wakeMarks(t, pool, id) == 1 {
				took[id] = time.Since(started)
			}
		}
		if ctx.Err() != nil {
			t.Fatalf("applied %v before the end of the run", took)
		}
		time.Sleep(5 * time.Millisecond)
	}
	wakeAcknowledged(t, stream, reader, last)
	fmt.Printf("MEASURED form=%s %s commit=%s round_trip=%s statements_per_wake=%.2f applied=%d unknown=%d give_ups=%d new_on_shared_subject=%s new_behind_the_old_ones=%s per_old_wake=%s exclusive_barriers=%d\n",
		os.Getenv("MEASURE_FORM"), durable, commit.Round(time.Microsecond), trip.Round(time.Microsecond), float64(barriers.statements.Load()-asked)/float64(max(applied+unknown, 1)), applied, unknown, giveUps, took["new-shared"].Round(time.Millisecond), took["new-own"].Round(time.Millisecond),
		(took["new-own"] / time.Duration(max(applied+unknown, 1))).Round(time.Microsecond), barriers.taken.Load()-before)
}
