package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The monitor leaves the known-session bucket to the store while a grant prevents it from
// reading the bucket. Once the grant arrives, the store finds the bucket missing and the
// monitor includes it again. The topology is applied while the user's grant is still everything,
// and its known-session bucket deleted, before the grant narrows to the listener's: no listener's
// grant makes the stream or a bucket.
func TestTheMonitorLeavesTheKnownSessionBucketToAStoreThatCannotReadIt(t *testing.T) {
	// Not parallel: it sets NATS_NKEY_SEED for the whole process (t.Setenv).
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	provisionTopology(t, grant.URL, seed)
	admin, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect to delete the known-session bucket: %v", err)
	}
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream to delete the known-session bucket: %v", err)
	}
	if err := adminJS.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket the topology made: %v", err)
	}
	admin.Close()
	grant.Grant(t, grantBeforeKnownSessions()...)
	t.Setenv("NATS_NKEY_SEED", seed)
	start := time.Now()
	fake := clocktest.New(start)
	storeClient, err := bus.Connect([]string{grant.URL}, bus.WithName("known-store"),
		bus.WithReconnectErrClock(fake.Now))
	if err != nil {
		t.Fatalf("connect the store's user: %v", err)
	}
	t.Cleanup(storeClient.Close)
	known, err := session.OpenKnownSessions(t.Context(), storeClient.Conn,
		session.WithKnownSessionTimers(fake))
	if err != nil {
		t.Fatalf("open the known-session store under a grant that does not carry its bucket: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if !known.Unreadable() {
		t.Fatal("the store does not report its bucket unreadable under a grant that does not carry it, so this test says nothing about that hub")
	}
	// The monitor's reads go on a connection of their own, so the server's log tells them from the
	// store's own attempts by the connection's id.
	monitorClient, err := bus.Connect([]string{grant.URL}, bus.WithName("monitor"))
	if err != nil {
		t.Fatalf("connect the monitor's user: %v", err)
	}
	t.Cleanup(monitorClient.Close)
	cid, err := monitorClient.Conn.GetClientID()
	if err != nil {
		t.Fatalf("read the monitor connection's id: %v", err)
	}
	refused := func() int { return refusedKnownReads(grant, cid) }
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	copied := listenerCopiedBuckets(false)
	missing := &missingBuckets{}
	tick := func() {
		checkCopiedBuckets(context.Background(), logger, monitorClient.JS(), monitoredBuckets(copied, known), missing)
	}

	for range 3 {
		tick()
	}
	if n := refused(); n != 0 {
		t.Errorf("three ticks sent %d reads of KV_%s the server refused, want 0 while the store cannot read it", n, bus.KnownSessionBucket)
	}
	if n := strings.Count(logs.String(), "listener could not read whether its KV buckets exist"); n != 0 {
		t.Errorf("three ticks logged %d WARNs of a failed read, want 0:\n%s", n, logs.String())
	}
	if slices.Contains(missing.list(), bus.KnownSessionBucket) {
		t.Errorf("missing = %v names %s, which no read found missing", missing.list(), bus.KnownSessionBucket)
	}

	grant.Grant(t, append(grantBeforeKnownSessions(), bucketGrant(bus.KnownSessionBucket)...)...)
	fake.AwaitArmedAt(t, "the store's first repair", start.Add(bus.CopiedBucketNoGrantBackoff))
	fake.Advance(bus.CopiedBucketNoGrantBackoff)
	deadline := time.Now().Add(15 * time.Second)
	for !slices.Contains(missing.list(), bus.KnownSessionBucket) {
		if time.Now().After(deadline) {
			t.Fatalf("15 s after the grant arrived the tick still names %v, want %s among them: the store found the bucket missing and the tick never read it (Unreadable %t)", missing.list(), bus.KnownSessionBucket, known.Unreadable())
		}
		time.Sleep(100 * time.Millisecond)
		tick()
	}
	if n := refused(); n != 0 {
		t.Errorf("the ticks sent %d reads of KV_%s the server refused, want 0", n, bus.KnownSessionBucket)
	}
}

// refusedKnownReads counts the reads of the known-session bucket's stream the server refused the
// connection cid on grant's server: each is `Permissions Violation for Publish to
// "$JS.API.STREAM.INFO.KV_envoy_known_sessions"` on that connection's line of the server's trace.
func refusedKnownReads(server interface{ Log() string }, cid uint64) int {
	return refusedBucketReads(server.Log(), cid, bus.KnownSessionBucket)
}

// A zero cid counts the bucket's refusals on every connection in the trace.
func refusedBucketReads(trace string, cid uint64, bucket string) int {
	connection := fmt.Sprintf(" cid:%d ", cid)
	refusal := `->> [-ERR Permissions Violation for Publish to "$JS.API.STREAM.INFO.KV_` + bucket + `"]`
	count := 0
	for line := range strings.SplitSeq(trace, "\n") {
		if strings.Contains(line, refusal) && (cid == 0 || strings.Contains(line, connection)) {
			count++
		}
	}
	return count
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// A start on a hub whose users were rendered before the known-session bucket's grant, with every
// other copied bucket there, goes on at once, and never asks for the known-session bucket: the
// start's wait does not read that bucket at all (awaitCopiedBuckets, optionalCopiedBucket), so the
// server refuses it no read. A wait that reads that bucket even once fails this test: the server
// refuses the read (1 here). So does a wait that waits a refused read out for its whole
// ten-second bound, which keeps such a listener's /v1 shut until about 12 s after it begins
// listening, past the bound of TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet
// (v1OpenWithoutTheBucket).
func TestAStartGoesOnAtOnceOverAKnownSessionBucketTheServerRefuses(t *testing.T) {
	// Not parallel: it sets NATS_NKEY_SEED for the whole process (t.Setenv).
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{grant.URL}, bus.WithName("refused-start"))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	conn, js := client.Connection(), client.JS()
	copied := listenerCopiedBuckets(false)
	for _, bucket := range copied {
		if _, err := bus.CreateCopiedBucket(t.Context(), conn, js, bucket, 1); err != nil {
			t.Fatalf("create %s: %v", bucket, err)
		}
	}
	grant.Grant(t, grantBeforeKnownSessions()...)
	missing := &missingBuckets{}
	began := time.Now()
	if err := awaitCopiedBuckets(context.Background(), logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{}), js, copied, missing); err != nil {
		t.Fatalf("the wait: %v", err)
	}
	within := 2 * time.Second
	if took := time.Since(began); took > within {
		t.Fatalf("the wait took %s over a known-session bucket the server refuses, every other bucket there, want within %s: the refusal ends the read", took.Round(time.Millisecond), within)
	}
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("read the connection's id: %v", err)
	}
	if n := refusedKnownReads(grant, cid); n != 0 {
		t.Fatalf("the server refused %d reads of KV_%s, want 0: the start's wait does not read the bucket it serves without", n, bus.KnownSessionBucket)
	}
	if names := missing.list(); len(names) != 0 {
		t.Fatalf("missing = %v, want none: no read found a bucket missing", names)
	}
}

=======
// A start on a hub whose users were rendered before the known-session bucket's grant, with every
// other copied bucket there, goes on at once, and never asks for the known-session bucket: the
// start's wait does not read that bucket at all (awaitCopiedBuckets, optionalCopiedBucket), so the
// server refuses it no read. A wait that reads that bucket even once fails this test: the server
// refuses the read (1 here). So does a wait that waits a refused read out for its whole
// ten-second bound, which keeps such a listener's /v1 shut until about 12 s after it begins
// listening, past the bound of TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet
// (v1OpenWithoutTheBucket).
func TestAStartGoesOnAtOnceOverAKnownSessionBucketTheServerRefuses(t *testing.T) {
	// Not parallel: it sets NATS_NKEY_SEED for the whole process (t.Setenv).
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{grant.URL}, bus.WithName("refused-start"))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	conn, js := client.Connection(), client.JS()
	copied := listenerCopiedBuckets(false)
	bustest.Fixture(conn)
	grant.Grant(t, grantBeforeKnownSessions()...)
	missing := &missingBuckets{}
	began := time.Now()
	if err := awaitCopiedBuckets(context.Background(), logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{}), js, copied, missing); err != nil {
		t.Fatalf("the wait: %v", err)
	}
	within := 2 * time.Second
	if took := time.Since(began); took > within {
		t.Fatalf("the wait took %s over a known-session bucket the server refuses, every other bucket there, want within %s: the refusal ends the read", took.Round(time.Millisecond), within)
	}
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("read the connection's id: %v", err)
	}
	if n := refusedKnownReads(grant, cid); n != 0 {
		t.Fatalf("the server refused %d reads of KV_%s, want 0: the start's wait does not read the bucket it serves without", n, bus.KnownSessionBucket)
	}
	if names := missing.list(); len(names) != 0 {
		t.Fatalf("missing = %v, want none: no read found a bucket missing", names)
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// readOutcome is what a scripted read of one bucket's stream answers.
type readOutcome int

const (
	readPresent readOutcome = iota
	// readSlow is a read the hub answers present after slowRead, or one that ends with the read's
	// own context first, as a real read does.
	readSlow
)

// slowRead is how long a readSlow read takes: past a one-second bound on the known-session read,
// well inside bucketCheckTimeout.
const slowRead = 2 * time.Second

// scriptedJetStream answers each read of a bucket's stream (StreamInfo, the one call readBuckets
// makes) by the script's outcome for the bucket's nth read, n counted per bucket from 1. Every
// other call panics: the start's wait makes none.
type scriptedJetStream struct {
	natsgo.JetStreamContext
	script func(bucket string, n int) readOutcome
	mu     sync.Mutex
	reads  map[string]int
}

func (s *scriptedJetStream) StreamInfo(stream string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	bucket := strings.TrimPrefix(stream, "KV_")
	s.mu.Lock()
	s.reads[bucket]++
	outcome := s.script(bucket, s.reads[bucket])
	s.mu.Unlock()
	if outcome == readSlow {
		ctx := context.Background()
		for _, opt := range opts {
			if bounded, ok := opt.(natsgo.ContextOpt); ok {
				ctx = bounded.Context
			}
		}
		select {
		case <-time.After(slowRead):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &natsgo.StreamInfo{Config: natsgo.StreamConfig{Name: stream}}, nil
}

// A hub that is slower than one second on the known-session bucket's read holds no start: the
// start's wait does not read that bucket (awaitCopiedBuckets, optionalCopiedBucket). Here every
// read of that bucket would take slowRead, and the others answer at once. A wait that bounds that
// read alone at one second and holds its turn on a failed read with no refusal fails this test: it
// holds the start for good on such a hub. So does a wait that reads that bucket at all.
func TestAStartIsNotHeldByASlowKnownSessionRead(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName("slow-known-read"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js := &scriptedJetStream{reads: map[string]int{}, script: func(bucket string, _ int) readOutcome {
		if bucket == bus.KnownSessionBucket {
			return readSlow
		}
		return readPresent
	}}
	missing := &missingBuckets{}
	done := make(chan error, 1)
	go func() {
		done <- awaitCopiedBuckets(context.Background(), logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{}), js, listenerCopiedBuckets(false), missing)
	}()
	within := 3*slowRead + 2*bucketWaitInterval
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the wait returned %v with every bucket present, want nil", err)
		}
	case <-time.After(within):
		js.mu.Lock()
		reads := js.reads[bus.KnownSessionBucket]
		js.mu.Unlock()
		t.Fatalf("the wait was still held %s into a start whose every bucket reads present, after %d reads of %s that each took %s: the read's bound is shorter than the hub", within, reads, bus.KnownSessionBucket, slowRead)
	}
	if names := missing.list(); len(names) != 0 {
		t.Fatalf("missing = %v after a start whose every bucket reads present, want none", names)
	}
	if n := js.reads[bus.KnownSessionBucket]; n != 0 {
		t.Fatalf("the wait read %s %d times, want 0: a start does not wait for the bucket it serves without", bus.KnownSessionBucket, n)
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Over twenty-five minutes of a clustered listener's life on fake clocks — keeper ticking every
// 30 s, self-health monitor ticking every 30 s, and the known-session store retrying — a NATS user
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Over twenty-five minutes of a clustered listener's life on a fake clock — keeper ticking every
// 30 s, self-health monitor ticking every 30 s, and the known-session store retrying — a NATS user
=======
// Over twenty-five minutes of a clustered listener's life on a fake clock — self-health monitor
// ticking every 30 s, and the known-session store retrying — a NATS user
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// whose grant lacks KV_envoy_known_sessions sends at most one refused STREAM.INFO request per ten
// minutes (at 0, 10 and 20 minutes), even across a reconnect at 5 minutes. It logs the refusal
// once until the server answers again (one async WARN, one store WARN, zero monitor refusal
// warnings, and zero ERROR lines). Once the grant arrives, the store opens the bucket at
// the next probe; revoking the grant logs one more async WARN and suppresses a second refusal.
// The cluster's admin applies the topology first, at its three copies: no listener's grant makes
// the stream or a bucket.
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
		return "trace: true\n" + nkeyAuthorization(admin, entry)
	}
	cluster := testnats.StartClusterConfig(t, 3, config(before))
	testnats.Provisioned(t, cluster.URL(), testnats.WithMaxBytesCap(provisionedMaxBytes))
	server := cluster.Servers[0]
	start := time.Now()
	fake := clocktest.New(start)
	// The keeper ticks on a fake of its own, which no other timer shares, so the wait for its next
	// tick's arm returns only once the pass the last move fired has ended.
	keeps := clocktest.New(start)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	client, err := bus.ConnectOwningStream([]string{server.URL()},
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReplicas(3),
		bus.WithKeptBuckets(bus.ListenerBuckets()...), bus.WithKeepClock(keeps),
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	client, err := bus.ConnectOwningStream([]string{server.URL()},
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReplicas(3),
		bus.WithKeptBuckets(bus.ListenerBuckets()...), bus.WithKeepClock(fake),
=======
	client, err := bus.Connect([]string{server.URL()},
		bus.WithEnvironment(testnats.SeedOnly(seed)),
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		bus.WithReconnectErrClock(fake.Now), bus.WithLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	cid, err := client.Conn.GetClientID()
	if err != nil {
		t.Fatalf("read the listener connection's ID: %v", err)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// The sweep's start pass collects chunks once the bucket opens, and that reads the bucket's
	// stream state outside the watcher (kvchunk.CollectionReady), so EndWatch below does not wait
	// for it. A Ready that answers only when the store stops keeps that read from crossing the
	// revoke. The store's open and serve waits run to the give-up: the bucket's open after the grant
	// creates its watcher on a three-member cluster, which a loaded machine can take past the
	// store's own 10 s serve wait, and the retry after a failed create waits on the fake clock this
	// row moves no further. For the same reason the store's repair attempts after the grant are
	// reported to the row (granted, attempts): one that fails logs nothing, and its retry waits on
	// that clock too.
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	known, err := session.OpenKnownSessions(t.Context(), client.Conn, session.WithKnownSessionReplicas(3),
		session.WithKnownSessionLogger(logger.Slog()), session.WithKnownSessionTimers(fake))
=======
	known, err := session.OpenKnownSessions(t.Context(), client.Conn,
		session.WithKnownSessionLogger(logger.Slog()), session.WithKnownSessionTimers(fake))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
	// The replacement connection has a different ID. Count every refusal on this test's cluster.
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	keeps.AwaitArmedAt(t, "keeper's first pass", start.Add(tick))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	fake.AwaitArmedAt(t, "keeper's first pass", start.Add(tick))
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	fake.AwaitArmedAt(t, "store's first repair", start.Add(backoff))
	if got := refused(); got != 1 {
		t.Fatalf("refused reads at startup = %d, want 1", got)
	}
	advance := func(from, through time.Duration) {
		t.Helper()
		for elapsed := from; elapsed <= through; elapsed += tick {
			fake.Set(start.Add(elapsed))
			keeps.Set(start.Add(elapsed))
			checkMonitoredBuckets(t.Context(), logger, client.JS(), copied, known, missing)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			keeps.AwaitArmedAt(t, "keeper's next pass", start.Add(elapsed+tick))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			fake.AwaitArmedAt(t, "keeper's next pass", start.Add(elapsed+tick))
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			if elapsed%backoff == 0 && elapsed < 3*backoff {
				fake.AwaitArmedAt(t, "store's next repair", start.Add(elapsed+backoff))
			}
			want := min(1+int(elapsed/backoff), 3)
			if got := refused(); got != want {
				t.Fatalf("refused reads at %s = %d, want %d", elapsed, got, want)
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
	if testwait.Holds(100*time.Millisecond, time.Millisecond, func() bool { return refused() != 1 }) {
		t.Fatalf("refused reads after reconnect at 5m = %d, want 1 across both connections", refused())
	}
	t.Logf("5m: reconnected inside grant backoff; %d refused read across all connections (0 on reconnect)", refused())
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
	monitorWarnings := strings.Count(logs.String(), "listener could not read whether its KV buckets exist")
	asyncWarns, otherLevels := warningCounts(asyncRefusal)
	if storeWarnings != 1 || storeOtherLevels != 0 || monitorWarnings != 0 || asyncWarns != 1 || otherLevels != 0 {
		t.Fatalf("warnings: store=%d monitor=%d async=%d; other levels: store=%d async=%d\n%s",
			storeWarnings, monitorWarnings, asyncWarns, storeOtherLevels, otherLevels, logs.String())
	}
	t.Logf("25m: %d refused reads; warnings: async=%d store=%d monitor=%d; async at other levels=%d",
		refused(), asyncWarns, storeWarnings, monitorWarnings, otherLevels)

	after := append(slices.Clone(before), bucketGrant(bus.KnownSessionBucket)...)
	if err := cluster.ReloadMember(t, 0, config(after)); err != nil {
		t.Fatalf("grant the known-session bucket: %v", err)
	}
	granted.Store(true)
	advance(25*time.Minute+tick, 30*time.Minute)
	retry := start.Add(30*time.Minute + time.Second)
	testwait.Until(t, "store's retry after opening the bucket, armed for "+retry.String(), func() ([]time.Time, bool) {
		// An attempt that failed arms its retry later on the fake clock, which this row moves no
		// further, so the retry after an open can no longer come.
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
		// A failed watch create is retried on the fake clock, which this row moves no further, so
		// the open can no longer come.
		if strings.Contains(line, "known session store watch failed") {
			t.Fatalf("the store's watch of the granted bucket failed, and its retry waits on a clock this row no longer moves: %s", line)
		}
		return strings.Contains(line, "the known-session bucket is open;")
	})
	if !known.Opened() || bus.CopiedBucketGrantWait(conn, bus.KnownSessionBucket) != 0 {
		t.Fatal("the granted bucket did not open and clear the backoff")
	}

	// EndWatch waits for the watcher's reads in flight, the sweep's start pass is held above and
	// the keeper's last pass ended before advance returned, so no background read of the stream is
	// refused after the revoke.
	known.EndWatch(t.Context())
	if err := cluster.ReloadMember(t, 0, config(before)); err != nil {
		t.Fatalf("revoke the known-session bucket: %v", err)
	}
	// Explicit reads bypass the schedule here to show a new refusal is logged, but a second
	// refusal in the same episode is not. Both reads still get the server's permission error.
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
	if got := refused(); got != 5 {
		t.Fatalf("refused reads after revocation = %d, want 5", got)
	}
	t.Log("30m: grant answered and the store opened; after revocation: 5 refused reads total, 2 async refusal WARNs total")
}

// A start waiting on a required copied bucket whose grant the NATS server refuses asks the server
// at most once per ten minutes and logs the refusal once until the grant arrives, rather than
// probing and logging a failed read every bucketWaitInterval.
func TestAStartWaitsThroughARequiredBucketGrantBackoff(t *testing.T) {
	t.Parallel()
	const bucket = bus.SessionBucket
	const subject = "$JS.API.STREAM.INFO.KV_" + bucket
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	start := time.Now()
	fake := clocktest.New(start)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithLogger(logger.Slog()), bus.WithReconnectErrClock(fake.Now))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	grant.Grant(t, slices.DeleteFunc(grantBeforeKnownSessions(), func(s string) bool { return s == subject })...)
	cid, err := client.Conn.GetClientID()
	if err != nil {
		t.Fatalf("read the listener connection's ID: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- awaitCopiedBucketsOn(ctx, logger, client.JS(), []string{bucket}, &missingBuckets{}, fake)
	}()
	const backoff = bus.CopiedBucketNoGrantBackoff
	fake.AwaitArmedAt(t, "start's first wait", start.Add(bucketWaitInterval))
	for i := 1; i <= 3; i++ {
		fake.Set(start.Add(time.Duration(i) * bucketWaitInterval))
		fake.AwaitArmedAt(t, "start's next wait", start.Add(time.Duration(i+1)*bucketWaitInterval))
	}
	fake.Set(start.Add(backoff - bucketWaitInterval))
	fake.AwaitArmedAt(t, "start's next wait at the end of backoff", start.Add(backoff))
	if got := refusedBucketReads(grant.Log(), cid, bucket); got != 1 {
		t.Fatalf("startup's refused reads during backoff = %d, want 1", got)
	}
	testwait.Next(t, "startup's async refusal warning", logs.Stream(), func(line string) bool {
		return strings.Contains(line, "envoy nats async error") && strings.Contains(line, subject) &&
			strings.Contains(line, `"level":"WARN"`)
	})
	if text := logs.String(); strings.Count(text, "envoy nats async error") != 1 ||
		strings.Contains(text, "listener could not read whether its KV buckets exist") {
		t.Fatalf("startup should log one async refusal and no repeated read failures:\n%s", text)
	}

	grant.Grant(t, grantBeforeKnownSessions()...)
	fake.Set(start.Add(backoff))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("startup wait after the grant arrived: %v", err)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("startup did not finish after the grant arrived")
	}
	if got := refusedBucketReads(grant.Log(), cid, bucket); got != 1 {
		t.Fatalf("startup's refused reads after the grant arrived = %d, want 1", got)
	}
	t.Log("startup: 1 refused read, 1 async refusal WARN, 0 failed-read WARNs; the wait finished when the grant arrived")
}
