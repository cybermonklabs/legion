//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheListenerAsksADeniedBucketAtMostOncePerTenMinutesAndLogsOnce(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, admin := testnats.User(t)
	before := grantBeforeKnownSessions()
	config := func(grant []string) string {
		quoted := make([]string, len(grant))
		for i, subject := range grant {
			quoted[i] = fmt.Sprintf("%q", subject)
		}
		entry := fmt.Sprintf("{nkey: %q, permissions: {publish: {allow: [%s]}}}", user, strings.Join(quoted, ", "))
		return "trace: true\n" + nkeyAuthorization(t, admin, entry)
	}
	cluster := testnats.StartClusterConfig(t, 3, config(before))
	bustest.ProvisionURL(t, cluster.URL(), 3)
	server := cluster.Servers[0]
	start := time.Now()
	fake := clocktest.New(start)
	keeps := clocktest.New(start)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	client, err := bus.ConnectOwningStream([]string{server.URL()},
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReplicas(3),
		bus.WithKeptBuckets(bus.ListenerBuckets()...), bus.WithKeepClock(keeps),
		bus.WithReconnectErrClock(fake.Now), bus.WithLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	cid, err := client.Conn.GetClientID()
	if err != nil {
		t.Fatalf("read the listener connection's ID: %v", err)
	}
	var granted atomic.Bool
	attempts := make(chan error, 16)
	known, err := session.OpenKnownSessions(t.Context(), client.Conn, session.WithKnownSessionReplicas(3),
		session.WithKnownSessionLogger(logger.Slog()), session.WithKnownSessionTimers(fake),
		session.WithKnownSessionOpenWait(untilGiveUp(t)), session.WithKnownSessionServeWait(untilGiveUp(t)),
		session.WithKnownSessionRepairs(func(err error) {
			if !granted.Load() {
				return
			}
			select {
			case attempts <- err:
			default:
			}
		}),
		session.WithKnownSessionTouches(session.KnownSessionTouches{Ready: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if !known.Unreadable() {
		t.Fatal("the denied bucket was not reported unreadable")
	}
	client.AddReconnectHook(known.Rewatch)
	reconnected := make(chan *natsgo.Conn, 1)
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		select {
		case reconnected <- conn:
		default:
		}
		return nil
	})
	refused := func() int {
		count := 0
		for _, member := range cluster.Servers {
			count += refusedKnownReads(member, 0)
		}
		return count
	}

	const tick = 30 * time.Second
	const backoff = bus.CopiedBucketNoGrantBackoff
	const stream = "KV_" + bus.KnownSessionBucket
	missing := &missingBuckets{}
	copied := listenerCopiedBuckets(false)
	keeps.AwaitArmedAt(t, "keeper's first pass", start.Add(tick))
	fake.AwaitArmedAt(t, "store's first repair", start.Add(backoff))
	if got := refused(); got != refusedReadSends {
		t.Fatalf("refusals of reads at startup = %d, want %d: the store's one read, refused on the shared connection and again on a connection of its own", got, refusedReadSends)
	}
	advance := func(from, through time.Duration) {
		t.Helper()
		for elapsed := from; elapsed <= through; elapsed += tick {
			fake.Set(start.Add(elapsed))
			keeps.Set(start.Add(elapsed))
			checkMonitoredBuckets(t.Context(), logger, client.JS(), copied, known, missing)
			keeps.AwaitArmedAt(t, "keeper's next pass", start.Add(elapsed+tick))
			if elapsed%backoff == 0 && elapsed < 3*backoff {
				fake.AwaitArmedAt(t, "store's next repair", start.Add(elapsed+backoff))
			}
			want := min(1+int(elapsed/backoff), 3) * refusedReadSends
			if got := refused(); got != want {
				t.Fatalf("refusals of reads at %s = %d, want %d: %d reads of the store, each refused on two connections", elapsed, got, want, want/refusedReadSends)
			}
		}
	}
	const reconnectAt = 5 * time.Minute
	advance(tick, reconnectAt)
	client.Sever()
	var conn *natsgo.Conn
	select {
	case conn = <-reconnected:
	case <-testwait.Context(t).Done():
		t.Fatal("the reconnect hook did not run after severing the connection")
	}
	newCID, err := conn.GetClientID()
	if err != nil || newCID == cid {
		t.Fatalf("replacement connection ID = %d (%v), want a new ID after %d", newCID, err, cid)
	}
	if wait := bus.CopiedBucketGrantWait(conn, bus.KnownSessionBucket); wait != backoff-reconnectAt {
		t.Fatalf("the reconnect left %s of grant backoff, want %s", wait, backoff-reconnectAt)
	}
	if testwait.Holds(100*time.Millisecond, time.Millisecond, func() bool { return refused() != refusedReadSends }) {
		t.Fatalf("refusals of reads after reconnect at 5m = %d, want %d across all connections: the startup read's alone", refused(), refusedReadSends)
	}
	t.Logf("5m: reconnected inside grant backoff; %d refusals of reads across all connections (0 on reconnect)", refused())
	advance(reconnectAt+tick, 25*time.Minute)
	asyncRefusal := func(line string) bool {
		return strings.Contains(line, "envoy nats async error") && strings.Contains(line, stream)
	}
	lines := logs.Stream()
	testwait.Next(t, "the first async refusal", lines, asyncRefusal)
	warningCounts := func(matches func(string) bool) (warns, other int) {
		for line := range strings.SplitSeq(logs.String(), "\n") {
			if matches(line) {
				if strings.Contains(line, `"level":"WARN"`) {
					warns++
				} else {
					other++
				}
			}
		}
		return warns, other
	}
	storeWarnings, storeOtherLevels := warningCounts(func(line string) bool {
		return strings.Contains(line, "the known-session bucket is not open")
	})
	keeperWarnings := strings.Count(logs.String(), "envoy nats keeper may not raise a bucket under its grant")
	monitorWarnings := strings.Count(logs.String(), "listener could not read whether its KV buckets exist")
	asyncWarns, otherLevels := warningCounts(asyncRefusal)
	if storeWarnings != 1 || storeOtherLevels != 0 || keeperWarnings != 0 || monitorWarnings != 0 || asyncWarns != 1 || otherLevels != 0 {
		t.Fatalf("warnings: store=%d keeper=%d monitor=%d async=%d; other levels: store=%d async=%d\n%s",
			storeWarnings, keeperWarnings, monitorWarnings, asyncWarns, storeOtherLevels, otherLevels, logs.String())
	}
	t.Logf("25m: %d refusals of reads; warnings: async=%d store=%d keeper=%d monitor=%d; async at other levels=%d",
		refused(), asyncWarns, storeWarnings, keeperWarnings, monitorWarnings, otherLevels)

	after := append(slices.Clone(before), bucketGrant(bus.KnownSessionBucket)...)
	if err := cluster.ReloadMember(t, 0, config(after)); err != nil {
		t.Fatalf("grant the known-session bucket: %v", err)
	}
	granted.Store(true)
	advance(25*time.Minute+tick, 30*time.Minute)
	retry := start.Add(30*time.Minute + time.Second)
	testwait.Until(t, "store's retry after opening the bucket, armed for "+retry.String(), func() ([]time.Time, bool) {
		select {
		case err := <-attempts:
			if err != nil {
				t.Fatalf("the store's attempt to open the granted bucket failed, and its retry waits on a clock this row no longer moves: %v", err)
			}
		default:
		}
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, retry.Equal)
	})
	testwait.Next(t, "the store to open the bucket after the grant", lines, func(line string) bool {
		if strings.Contains(line, "known session store watch failed") {
			t.Fatalf("the store's watch of the granted bucket failed, and its retry waits on a clock this row no longer moves: %s", line)
		}
		return strings.Contains(line, "the known-session bucket is open;")
	})
	if !known.Opened() || bus.CopiedBucketGrantWait(conn, bus.KnownSessionBucket) != 0 {
		t.Fatal("the granted bucket did not open and clear the backoff")
	}

	known.EndWatch(t.Context())
	if err := cluster.ReloadMember(t, 0, config(before)); err != nil {
		t.Fatalf("revoke the known-session bucket: %v", err)
	}
	refuse := func() {
		t.Helper()
		_, err := client.JS().StreamInfo(stream)
		if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
			t.Fatalf("read after revocation = %v, want the permission refusal", err)
		}
	}
	refuse()
	testwait.Next(t, "the first refusal after revocation", lines, asyncRefusal)
	if got, other := warningCounts(asyncRefusal); got != 2 || other != 0 {
		t.Fatalf("first refusal after revocation: async refusal WARNs = %d, other levels = %d, want 2 and 0", got, other)
	}
	refuse()
	const marker = "envoy.test.grant-log-marker"
	if err := conn.Publish(marker, nil); err != nil {
		t.Fatalf("publish the refused log marker: %v", err)
	}
	testwait.Next(t, "async logs through the refusal of the marker", lines, func(line string) bool {
		return strings.Contains(line, "envoy nats async error") && strings.Contains(line, marker) &&
			strings.Contains(line, `"level":"ERROR"`)
	})
	if got, other := warningCounts(asyncRefusal); got != 2 || other != 0 {
		t.Fatalf("after revocation: async refusal WARNs = %d, other levels = %d, want 2 and 0\n%s", got, other, logs.String())
	}
	if got, want := refused(), 5*refusedReadSends; got != want {
		t.Fatalf("refusals of reads after revocation = %d, want %d: 5 reads, each refused on two connections", got, want)
	}
	t.Log("30m: grant answered and the store opened; after revocation: 5 refused reads, each on two connections, 2 async refusal WARNs total")
}
