//go:build unix

package main

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// addressStream creates the notification stream with persistent id id on the test's NATS account
// and returns that account's URL and a JetStream context on it.
func addressStream(t *testing.T, id string) (string, nats.JetStreamContext) {
	t.Helper()
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, id)
	return url, js
}

// addressDeliver publishes payloads on a Legion subject and has the writer insert and acknowledge
// each.
func addressDeliver(t *testing.T, w *writer, js nats.JetStreamContext, payloads ...string) {
	t.Helper()
	publishAll(t, js, "notifications.legion.p.state", payloads...)
	for range payloads {
		if err := w.insertAndAck(context.Background(), fetchOne(t, js)); err != nil {
			t.Fatal(err)
		}
	}
}

// addressRun runs the writer's command against natsURL and the ClickHouse addresses, in that
// order, and returns the channel its result arrives on. The test's end stops it and waits for it.
func addressRun(t *testing.T, natsURL string, addresses ...string) <-chan error {
	t.Helper()
	t.Setenv("NATS_URLS", natsURL)
	t.Setenv("CLICKHOUSE_URLS", strings.Join(addresses, ","))
	ctx, cancel := context.WithCancel(context.Background())
	finished, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		finished <- run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	return finished
}

// addressNamesEach reports whether message names each address, one mention per entry, so an
// address listed twice must be named twice. The longest goes first, so a shorter address is never
// found inside a longer one.
func addressNamesEach(message string, addresses ...string) bool {
	addresses = slices.SortedFunc(slices.Values(addresses), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, address := range addresses {
		i := strings.Index(message, address)
		if i < 0 {
			return false
		}
		message = message[:i] + message[i+len(address):]
	}
	return true
}

// Test 16, two addresses of one replica. Coverage rows are keyed by the replica's {replica} macro,
// so two addresses that answer one macro would let the row the writer keeps for one stand for the
// other. The writer's command must stop with a configuration error naming both addresses before it
// writes anything: over two replicas that answer the same macro ("named alike"), and over one
// replica listed twice ("listed twice").
func TestTwoAddressesOfOneReplicaStopTheWriter(t *testing.T) {
	for _, form := range []string{"named alike", "listed twice"} {
		t.Run(form, func(t *testing.T) {
			url, js := addressStream(t, "one-macro")
			cluster := newFakeCluster(t)
			first := cluster.replica("first")
			twin := first
			if form == "named alike" {
				twin = cluster.replica("first")
			}
			finished := addressRun(t, url, first.URL(), twin.URL())
			deadline := time.Now().Add(15 * time.Second)
			var err error
			for stopped := false; !stopped; {
				select {
				case err = <-finished:
					stopped = true
				case <-time.After(20 * time.Millisecond):
					if rows := first.allCoverage(); len(rows) > 0 {
						t.Fatalf("the writer runs over two addresses of replica \"first\" and wrote the rows %+v; want it stopped before any write", rows)
					}
					if time.Now().After(deadline) {
						t.Fatal("the writer still runs 15 s after it started over two addresses of replica \"first\"; want it stopped")
					}
				}
			}
			if !errors.As(err, new(configError)) || !addressNamesEach(err.Error(), first.URL(), twin.URL()) {
				t.Fatalf("the writer stopped with %v; want a configuration error naming %s and %s", err, first.URL(), twin.URL())
			}
			if _, cerr := js.ConsumerInfo(streamName, "event-store"); !errors.Is(cerr, nats.ErrConsumerNotFound) || len(first.raws()) != 0 || len(first.allCoverage()) != 0 {
				t.Fatalf("after the stop the durable reads %v, the replica holds %v and the rows %+v; want no durable, no message and no row", cerr, first.raws(), first.allCoverage())
			}
		})
	}
}

// Test 16, two addresses of one replica, the second down at start. The writer starts without it;
// once it answers, the coverage check reads its macro, finds it taken, and fails with the
// configuration error that stops the writer's command, naming both addresses.
func TestTwinAddressThatAnswersLateStopsTheWriter(t *testing.T) {
	ctx := context.Background()
	url, js := addressStream(t, "late-twin")
	cluster := newFakeCluster(t)
	first, twin := cluster.replica("first"), cluster.replica("first")
	twin.set(true, false)
	w := stepWriter(t, js, url, first, twin)
	if err := setUp(ctx, &w); err != nil {
		t.Fatalf("setup with the twin address down: %v; want it to start on the first", err)
	}
	addressDeliver(t, &w, js, "a-1")
	if id := w.clickhouse.identity(1); id != (replicaIdentity{}) || w.clickhouse.serving() != "first" {
		t.Fatalf("the writer serves %q and the twin address, down, has identity %+v; want \"first\" and none: the case judges nothing", w.clickhouse.serving(), id)
	}
	twin.set(false, false)
	err := w.checkCoverage(ctx)
	if !errors.As(err, new(configError)) || !addressNamesEach(err.Error(), first.URL(), twin.URL()) {
		t.Fatalf("the coverage check once the twin answers returned %v; want a configuration error naming %s and %s", err, first.URL(), twin.URL())
	}
}

// Test 16, an address down at start. The writer starts on the replica that answers, and stores,
// acknowledges and covers with the first address skipped: a check while it is still down reads no
// identity of it and writes no row of it. Once it answers, the next coverage check reads its
// {replica} macro and its display name, SYNCs it and writes its row through the serving replica at
// the serving replica's coverage.
func TestAddressDownAtStartIsReadOnceItAnswers(t *testing.T) {
	ctx := context.Background()
	url, js := addressStream(t, "down-at-start")
	cluster := newFakeCluster(t)
	first, second := cluster.replica("first"), cluster.replica("second")
	first.set(true, false)
	w := stepWriter(t, js, url, first, second)
	if err := setUp(ctx, &w); err != nil {
		t.Fatalf("setup with the first address down: %v; want it to start on the second", err)
	}
	addressDeliver(t, &w, js, "a-1", "a-2")
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatalf("the coverage check with the first address down: %v", err)
	}
	if raws, own := second.raws(), second.own(); w.clickhouse.serving() != "second" || raws["a-1"] != 1 || raws["a-2"] != 1 || !settled(js) || own.Covered != 2 {
		t.Fatalf("the writer serves %q, the second replica holds %v and its own row %+v, the durable settled %v; want a-1 and a-2 stored, acknowledged and covered on \"second\"", w.clickhouse.serving(), raws, own, settled(js))
	}
	if id, rows := w.clickhouse.identity(0), second.allCoverage(); id != (replicaIdentity{}) || slices.ContainsFunc(rows, func(row fakeCoverage) bool { return row.Replica == "first" }) {
		t.Fatalf("the first address, still down, has identity %+v and the second replica holds the rows %+v; want no identity and no row of \"first\": the case judges nothing", id, rows)
	}
	first.set(false, false)
	if err := w.checkCoverage(ctx); err != nil {
		t.Fatalf("the coverage check once the first address answers: %v", err)
	}
	want := replicaIdentity{macro: "first", display: "first.fake"}
	if id, row := w.clickhouse.identity(0), first.coverage("first"); id != want || row.Stream != checkpointKey("down-at-start") || row.Covered != 2 || row.LastSeen != 2 {
		t.Fatalf("once the first address answers it has identity %+v and its row %+v; want %+v and its row covering 2 with last_seen 2", id, row, want)
	}
}

// Test 16, an answer from another server. An address's first answer fixes the server it reaches,
// by X-ClickHouse-Server-Display-Name. When the address the writer serves answers as another
// server, as a pod's name that now reaches another replica would, that request fails like any
// other failed request, and the writer forgets the address's identity; the next setup reads the
// address's {replica} macro again and keeps the new display name.
func TestAnswerAsAnotherServerFailsTheRequest(t *testing.T) {
	ctx := context.Background()
	url, js := addressStream(t, "answered-as")
	cluster := newFakeCluster(t)
	first, second := cluster.replica("first"), cluster.replica("second")
	w := stepWriter(t, js, url, first, second)
	if err := setUp(ctx, &w); err != nil {
		t.Fatalf("setup over two replicas that answer: %v", err)
	}
	if id := w.clickhouse.identity(0); id != (replicaIdentity{macro: "first", display: "first.fake"}) || w.clickhouse.serving() != "first" {
		t.Fatalf("the writer serves %q and the first address has identity %+v; want \"first\" answering as first.fake: the case judges nothing", w.clickhouse.serving(), id)
	}
	first.answerAs("other.fake")
	err := w.checkCoverage(ctx)
	var answered errAnsweredAs
	if want := (errAnsweredAs{address: first.URL(), display: "other.fake", want: "first.fake"}); !errors.As(err, &answered) || answered != want {
		t.Fatalf("the coverage check over an answer as other.fake returned %v; want it failed as %v", err, want)
	}
	if id := w.clickhouse.identity(0); id != (replicaIdentity{}) || w.clickhouse.serving() != "second" {
		t.Fatalf("after the failed request the first address has identity %+v and the writer serves %q; want the identity forgotten and the writer moved to \"second\"", id, w.clickhouse.serving())
	}
	if err := setUp(ctx, &w); err != nil {
		t.Fatalf("setup after the failed request: %v", err)
	}
	if id, want := w.clickhouse.identity(0), (replicaIdentity{macro: "first", display: "other.fake"}); id != want {
		t.Fatalf("after the next setup the first address has identity %+v; want %+v, its macro read again", id, want)
	}
}

// Test 16, an address whose host resolves to more than one address. A Service's own name reaches
// whichever replica answers each connection, so the writer refuses it as a fault of its
// configuration before it sends anything; a pod's own name, which resolves to one address, is taken
// (the control). The writer's HTTP client dials the fake replica whatever the host, so only the
// lookup tells the two names apart.
func TestAddressResolvingToManyIsRefused(t *testing.T) {
	for _, v := range []struct {
		name, host string
		resolved   []string
	}{
		{"service", "clickhouse.example-store.svc.cluster.local", []string{"10.0.0.7", "10.0.0.8"}},
		{"pod", "clickhouse-0.clickhouse.example-store.svc.cluster.local", []string{"10.0.0.7"}},
	} {
		t.Run(v.name, func(t *testing.T) {
			url, js := addressStream(t, "resolve")
			replica := newFakeCluster(t).replica("first")
			w := stepWriter(t, js, url, replica)
			_, port, err := net.SplitHostPort(strings.TrimPrefix(replica.URL(), "http://"))
			if err != nil {
				t.Fatal(err)
			}
			address := "http://" + net.JoinHostPort(v.host, port)
			listener := replica.server.Listener.Addr().String()
			var dialer net.Dialer
			var dials atomic.Int32
			w.clickhouse.urls = []string{address}
			w.clickhouse.client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				dials.Add(1)
				return dialer.DialContext(ctx, network, listener)
			}}}
			var asked []string
			w.clickhouse.lookupHost = func(_ context.Context, host string) ([]string, error) {
				asked = append(asked, host)
				return v.resolved, nil
			}
			err = setUp(context.Background(), &w)
			if len(v.resolved) == 1 {
				if !slices.Equal(asked, []string{v.host}) {
					t.Fatalf("setup asked the lookup for %q; want %q once: the control judges nothing", asked, v.host)
				}
				if want := (replicaIdentity{macro: "first", display: "first.fake"}); err != nil || dials.Load() == 0 || w.clickhouse.identity(0) != want || replica.own().Stream != checkpointKey("resolve") {
					t.Fatalf("setup over %s, resolving to %v, returned %v after %d dials with identity %+v and the replica's own row %+v; want it taken as %+v and its first row written", address, v.resolved, err, dials.Load(), w.clickhouse.identity(0), replica.own(), want)
				}
				return
			}
			if !errors.As(err, new(configError)) || !addressNamesEach(err.Error(), append([]string{address}, v.resolved...)...) {
				t.Fatalf("setup over %s, resolving to %v, returned %v; want a configuration error naming the address and what it resolves to", address, v.resolved, err)
			}
			if id, rows := w.clickhouse.identity(0), replica.allCoverage(); !slices.Equal(asked, []string{v.host}) || dials.Load() != 0 || id != (replicaIdentity{}) || len(rows) != 0 {
				t.Fatalf("after the refusal the lookup was asked for %q, the replica was dialed %d times, the address has identity %+v and the replica holds the rows %+v; want %q once, no dial, no identity and no row", asked, dials.Load(), id, rows, v.host)
			}
		})
	}
}
