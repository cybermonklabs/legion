package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestListenerStateBucketIsCreatedAtTheConfiguredReplicas(t *testing.T) {
	t.Parallel()
	t.Run("one replica", func(t *testing.T) {
		kv := leaseBucket(t)
		status, err := kv.Status()
		if err != nil {
			t.Fatalf("read the bucket's status: %v", err)
		}
		bucket, ok := status.(*natsgo.KeyValueBucketStatus)
		if !ok {
			t.Fatalf("status is %T", status)
		}
		config := bucket.StreamInfo().Config
		if bucket.Bucket() != "envoy_listener" || bus.ListenerStateBucket != "envoy_listener" {
			t.Fatalf("bucket %q, constant %q, want envoy_listener", bucket.Bucket(), bus.ListenerStateBucket)
		}
		if config.Replicas != 1 || config.Storage != natsgo.FileStorage || config.MaxAge != 20*time.Minute || bucket.History() != 1 {
			t.Fatalf("replicas %d, storage %v, max age %s, history %d; want 1, file, 20m, 1",
				config.Replicas, config.Storage, config.MaxAge, bucket.History())
		}
	})
	t.Run("three replicas reach the server", func(t *testing.T) {
		conn := testnats.Connect(t, testnats.URL(t))
		t.Cleanup(conn.Close)
		_, err := openListenerState(t.Context(), conn, 3, listenerStateRequestWait)
		if err == nil || !strings.Contains(err.Error(), "replicas > 1 not supported") {
			t.Fatalf("open at 3 replicas on one server: %v, want the server's refusal of replicas > 1", err)
		}
		if errors.Is(err, errListenerStateRefused) {
			t.Fatalf("a refused replica count reads as a missing grant: %v", err)
		}
	})
}

func TestOpeningTheListenerStateBucketRaisesAnEarlierBuildsMaxAge(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{
		Bucket:   bus.ListenerStateBucket,
		History:  1,
		TTL:      10 * time.Minute,
		Storage:  natsgo.FileStorage,
		Replicas: 1,
	}); err != nil {
		t.Fatalf("create the bucket as an earlier build did: %v", err)
	}
	if _, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait); err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if info.Config.MaxAge != topology.ListenerStateMaxAge {
		t.Fatalf("the bucket keeps a record for %s after the open, want %s", info.Config.MaxAge, topology.ListenerStateMaxAge)
	}
}

func TestListenerStateBucketRefusalIsTheMissingGrant(t *testing.T) {
	// Not parallel: the refusal must arrive inside the open's 1.5 s (3 waits of 500 ms).
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>", "$JS.API.INFO")
	conn, err := testnats.ConnectSeed(t, grant.URL, seed, natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)

	_, err = openListenerState(t.Context(), conn, 1, 500*time.Millisecond)
	if !errors.Is(err, errListenerStateRefused) || !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("open without the grant: %v, want errListenerStateRefused wrapping the server's violation", err)
	}
	for _, want := range []string{"envoy_listener", "grant", `Publish to "$JS.API.STREAM.INFO.KV_envoy_listener"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %q", err, want)
		}
	}

	grant.Grant(t, "_INBOX.>", "$JS.API.>", "$KV.envoy_listener.>")
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open with the grant: %v", err)
	}
	l := testLease(kv, "pod-a", productionLeaseConfig(), time.Now)
	l.step()
	if !l.Holding() {
		t.Fatal("the lease was not taken under the grant")
	}

	conn.Close()
	if _, err := openListenerState(t.Context(), conn, 1, 500*time.Millisecond); err == nil || errors.Is(err, errListenerStateRefused) {
		t.Fatalf("open on a closed connection: %v, want a connection error that is not the refusal", err)
	}
}

func TestAReopenThatDialsAcrossTheStopLeavesNoLeaseConnection(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	lost, late := testnats.Connect(t, uri), testnats.Connect(t, uri)
	t.Cleanup(late.Close)
	lost.Close()
	held := &leaseConn{stepConn: stepConn{conn: lost}}
	l := &lease{disconnect: held.end}
	dialling, dial := make(chan struct{}), make(chan struct{})
	reopened := make(chan error, 1)
	go func() {
		_, err := held.reconnected(func() (*natsgo.Conn, error) {
			close(dialling)
			<-dial
			return late, nil
		})
		reopened <- err
	}()
	testwait.Receive(t, "the reopen to dial", dialling)
	closed := l.Disconnect()
	close(dial)
	if err := testwait.Receive(t, "the reopen to end", reopened); err != nil {
		t.Fatalf("the reopen under way at the stop: %v", err)
	}
	testwait.Receive(t, "the lease's connection to close", closed)
	if !late.IsClosed() {
		t.Error("the connection dialled across the stop is still open")
	}
	conn, err := held.reconnected(func() (*natsgo.Conn, error) {
		t.Error("a reopen after the stop dialled")
		return nil, natsgo.ErrConnectionClosed
	})
	if conn != nil || !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Errorf("a reopen after the stop = %v, %v, want no connection and %v", conn, err, natsgo.ErrConnectionClosed)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALeaseThatReadsADeletedBucketWritesTheServersErrorOnce(t *testing.T) {
	kv := leaseBucket(t)
	l := testLease(kv, "pod-a", productionLeaseConfig(), time.Now)
	js, err := kv.Conn().JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.ListenerStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	lines := eventlinetest.Install(t, eventline.Listener, "lease-read", time.Hour)
	if _, err := l.bucketState(t.Context()); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("read the deleted bucket's stream: %v, want %v", err, natsgo.ErrStreamNotFound)
	}
	want := []eventlinetest.APIError{{Family: "STREAM.INFO", Caller: "lease.bucketState", Code: int(natsgo.JSErrCodeStreamNotFound)}}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Errorf("the read wrote the API error lines %+v, want %+v", got, want)
	}
}

// With ENVOY_STREAMS_OPERATOR_MADE=1 the topology Job makes the lease's bucket. While the hub lacks
// it, the start opens no lease and goes on trying, and never answers that the pod delivers without
// one. A lease whose bucket goes later waits for it in the same way, on the connection it dials
// again. Neither asks the hub for a stream write, not even for a bucket with a shorter age.
func TestALeaseWaitsForTheBucketThatTheOperatorMakes(t *testing.T) {
	// Not parallel: the lease's connection reads the setting from the process's environment.
	t.Setenv(bus.StreamsOperatorMadeEnvVar, "1")
	uri := testnats.URL(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	writes := testnats.WatchStreamWrites(t, uri)
	requireNoWrite := func(when string) {
		t.Helper()
		if got := writes.Take(t); len(got) != 0 {
			t.Fatalf("the lease asked for %v %s, want no stream write", got, when)
		}
	}
	const shorter = 10 * time.Minute
	makeBucket := func() {
		t.Helper()
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.ListenerStateBucket, TTL: shorter, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("make the bucket as the operator does: %v", err)
		}
		writes.Take(t)
	}
	var logs lockedBuffer
	requireNamed := func(line string, from, tries int) {
		t.Helper()
		named := func() []map[string]any { return linesIn(logs.String(), line, map[string]any{"level": "ERROR"}) }
		awaitLeaseLogged(t, fmt.Sprintf("%d ERROR lines %q", from+tries, line), 15*time.Second, &logs, func() bool { return len(named()) >= from+tries })
		for _, try := range named()[from:] {
			if text := fmt.Sprint(try["error"]); !strings.Contains(text, "KV_"+bus.ListenerStateBucket+" is missing") || !strings.Contains(text, bus.RepairTopologyJob.String()) {
				t.Fatalf("a try's error %q names not the missing bucket and its maker", text)
			}
		}
	}

	opened := make(chan *lease, 1)
	go func() {
		opened <- openDeliveryLease(context.Background(), []string{uri}, 1, leaseTestMachine, "pod-waits", logging.NewWithWriter(leaseTestMachine, &logs), newNATSStart(listenerCredentialWait))
	}()
	requireNamed(listenerStateNotMadeLine, 0, 2)
	requireNoWrite("while the bucket was missing at its start")
	select {
	case l := <-opened:
		t.Fatalf("the open ended with the lease %v while the bucket was missing", l)
	default:
	}

	makeBucket()
	l := testwait.Receive(t, "the open to end once the bucket exists", opened)
	if l == nil {
		t.Fatalf("the open ended without a lease:\n%s", logs.String())
	}
	t.Cleanup(func() { l.bucket().Conn().Close() })
	l.Start(t.Context(), nil)
	awaitLeaseLogged(t, "pod-waits to hold the lease", 10*time.Second, &logs, l.Holding)
	requireNoWrite("as it opened a bucket with a shorter age")

	first := l.bucket().Conn()
	if err := js.DeleteKeyValue(bus.ListenerStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	writes.Take(t)
	first.Close()
	requireNamed(leaseBucketReopenFailedLine, len(linesIn(logs.String(), leaseBucketReopenFailedLine, map[string]any{"level": "ERROR"})), 2)
	requireNoWrite("while the bucket was missing under a lease")

	makeBucket()
	awaitLeaseLogged(t, "pod-waits to hold the lease in the bucket made again", 30*time.Second, &logs, func() bool {
		return len(linesIn(logs.String(), leaseBucketReopenedLine, map[string]any{})) > 0 && l.Holding()
	})
	if l.bucket().Conn() == first {
		t.Fatal("the lease went on with its closed connection")
	}
	requireNoWrite("as it opened the bucket made again")
}

func TestEveryReopenTryTheGrantRefusesIsLoggedAtError(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>", "$JS.API.>", "$KV.envoy_listener.>")
	var mu sync.Mutex
	var dialled []*natsgo.Conn
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range dialled {
			conn.Close()
		}
	})
	dial := func() (*natsgo.Conn, error) {
		conn, err := bus.Dial("envoy-listener-lease pod-refused", []string{grant.URL}, testnats.SeedOnly(seed))
		if err == nil {
			mu.Lock()
			dialled = append(dialled, conn)
			mu.Unlock()
		}
		return conn, err
	}
	conn, err := dial()
	if err != nil {
		t.Fatalf("dial the lease's connection: %v", err)
	}
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the bucket under the grant: %v", err)
	}
	var logs lockedBuffer
	first := conn
	l := newLease(kv, leaseTestMachine, "pod-refused", productionLeaseConfig(), time.Now, logging.NewWithWriter(leaseTestMachine, &logs), func(ctx context.Context) (bus.KeyValue, error) {
		if conn.IsClosed() {
			redialled, err := dial()
			if err != nil {
				return bus.KeyValue{}, err
			}
			conn = redialled
		}
		return openListenerState(ctx, conn, 1, 100*time.Millisecond)
	})
	l.Start(t.Context(), nil)
	awaitLeaseLogged(t, "pod-refused to hold the lease", 10*time.Second, &logs, l.Holding)

	grant.Grant(t, "_INBOX.>", "$JS.API.INFO")
	first.Close()
	refused := func() []map[string]any { return linesIn(logs.String(), leaseBucketReopenFailedLine, map[string]any{}) }
	awaitLeaseLogged(t, "two reopen tries the grant refused", 30*time.Second, &logs, func() bool { return len(refused()) >= 2 })
	for i, try := range refused() {
		if try["level"] != "ERROR" || !strings.Contains(fmt.Sprint(try["error"]), "lacks the grant for KV bucket "+bus.ListenerStateBucket) {
			t.Fatalf("reopen try %d = %v, want an ERROR naming the missing grant; the lease logged:\n%s", i+1, try, logs.String())
		}
	}
	for i, want := range []string{"1s", "2s"} {
		if got := refused()[i]["retry_in"]; got != want {
			t.Fatalf("reopen try %d retry_in = %v, want %s; the lease logged:\n%s", i+1, got, want, logs.String())
		}
	}
}

func TestListenerStateBucketRefusalClassification(t *testing.T) {
	t.Parallel()
	violation := func(subject string) error {
		return fmt.Errorf("%w: Permissions Violation for Publish to %q", natsgo.ErrPermissionViolation, subject)
	}
	stale := violation("$JS.API.STREAM.INFO.KV_envoy_listener")
	for _, tc := range []struct {
		name               string
		err, before, after error
		refused            bool
	}{
		{name: "stream info refused", err: natsgo.ErrTimeout, after: violation("$JS.API.STREAM.INFO.KV_envoy_listener"), refused: true},
		{name: "stream create refused", err: natsgo.ErrTimeout, after: violation("$JS.API.STREAM.CREATE.KV_envoy_listener"), refused: true},
		{name: "direct get refused", err: natsgo.ErrTimeout, after: violation("$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.lease.listener-box-a"), refused: true},
		{name: "key write refused", err: natsgo.ErrTimeout, after: violation("$KV.envoy_listener.lease.listener-box-a"), refused: true},
		{name: "the open's own error", err: violation("$JS.API.STREAM.INFO.KV_envoy_listener"), refused: true},
		{name: "another bucket", err: natsgo.ErrTimeout, after: violation("$JS.API.STREAM.INFO.KV_envoy_listener_other")},
		{name: "another bucket's keys", err: natsgo.ErrTimeout, after: violation("$KV.envoy_listeners.x")},
		{name: "a subscription refusal", err: natsgo.ErrTimeout, after: fmt.Errorf("%w: Permissions Violation for Subscription to %q", natsgo.ErrPermissionViolation, "$KV.envoy_listener.>")},
		{name: "unchanged last error", err: natsgo.ErrTimeout, before: stale, after: stale},
		{name: "a timeout alone", err: natsgo.ErrTimeout},
		{name: "a refusal another send could have drawn", err: fmt.Errorf("%w: %w: %w", bus.ErrPublishUncertain, bus.ErrPublishUnconfirmed, natsgo.ErrTimeout), after: violation("$JS.API.STREAM.INFO.KV_envoy_listener")},
		{name: "not a violation", err: natsgo.ErrTimeout, after: errors.New(`Permissions Violation for Publish to "$KV.envoy_listener.x"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := listenerStateRefusal(tc.err, tc.before, tc.after) != nil; got != tc.refused {
				t.Fatalf("refused = %v, want %v", got, tc.refused)
			}
		})
	}
}
