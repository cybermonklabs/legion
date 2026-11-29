package cistore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// droppingDeliveries relays every connection a client makes to the NATS server at target, and drops
// each message a push consumer sends the client, its records, idle heartbeats and flow control
// alike: the client hears nothing from any consumer it makes, as it hears nothing from a server that
// has stalled, while each request it sends, a consumer's create among them, reaches the server and
// each reply comes back. The server delivers a consumer's record under the subject it was stored
// under, with an acknowledgement reply of `$JS.ACK.`, which nats.go reads the record's metadata
// from, and sends its heartbeats and flow control on the consumer's deliver subject, an inbox
// nats.go made for it, `_INBOX.<id>`; nats.go takes the replies to its requests on
// `_INBOX.<id>.<token>` (nats.go v1.55.0 nats.go, NewInbox and initNewResp). So the relay drops a
// MSG or an HMSG whose reply is a `$JS.ACK.` subject or whose subject is an `_INBOX.` subject of two
// tokens. It returns the URL a client connects to it on, which is target's with the relay's
// address.
func droppingDeliveries(t *testing.T, target string) string {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the relay relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	track := func(conn net.Conn) {
		mu.Lock()
		defer mu.Unlock()
		conns = append(conns, conn)
	}
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			track(client)
			go relayDroppingDeliveries(client, server.Host, track)
		}
	}()
	relayed := *server
	relayed.Host = listener.Addr().String()
	return relayed.String()
}

// relayDroppingDeliveries relays client to a connection of its own to the server at target until
// either ends: what the client sends goes on as it is, and what the server sends goes on op by op,
// but for each MSG and HMSG of a push consumer (droppingDeliveries).
func relayDroppingDeliveries(client net.Conn, target string, track func(net.Conn)) {
	server, err := net.Dial("tcp", target)
	if err != nil {
		_ = client.Close()
		return
	}
	track(server)
	defer func() {
		_ = server.Close()
		_ = client.Close()
	}()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	from := bufio.NewReader(server)
	for {
		line, err := from.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := bytes.Fields(line)
		if len(fields) < 2 || !(bytes.Equal(fields[0], []byte("MSG")) || bytes.Equal(fields[0], []byte("HMSG"))) {
			if _, err := client.Write(line); err != nil {
				return
			}
			continue
		}
		// The op's last field is the size of what follows it, headers included, before its CRLF.
		size, err := strconv.Atoi(string(fields[len(fields)-1]))
		if err != nil {
			return
		}
		body := make([]byte, size+2)
		if _, err := io.ReadFull(from, body); err != nil {
			return
		}
		if consumerSent(fields) {
			continue
		}
		if _, err := client.Write(append(line, body...)); err != nil {
			return
		}
	}
}

// consumerSent reports whether a MSG or HMSG op, split into fields, is one a push consumer sent: a
// record, whose reply is a `$JS.ACK.` subject, or a heartbeat or flow control message, sent on the
// consumer's deliver subject (droppingDeliveries). A MSG with a reply has five fields and an HMSG
// with one six, the reply fourth.
func consumerSent(fields [][]byte) bool {
	if inbox, ok := bytes.CutPrefix(fields[1], []byte(natsgo.InboxPrefix)); ok && !bytes.Contains(inbox, []byte(".")) {
		return true
	}
	withReply := 5
	if bytes.Equal(fields[0], []byte("HMSG")) {
		withReply = 6
	}
	return len(fields) == withReply && bytes.HasPrefix(fields[3], []byte("$JS.ACK."))
}

// watchTimes is a bucket's jetstream handle that records when each watch was asked for.
type watchTimes struct {
	jetstream.KeyValue
	mu sync.Mutex
	at []time.Time
}

func (w *watchTimes) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	w.mu.Lock()
	w.at = append(w.at, time.Now())
	w.mu.Unlock()
	return w.KeyValue.Watch(ctx, keys, opts...)
}

// times is when each watch was asked for, oldest first.
func (w *watchTimes) times() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.at)
}

// consumerCreate is one consumer create of a watch of the verify requests the server took, as the
// test's subscription to the creates got it: when, and how the consumer starts delivering,
// "last_per_subject" for a new watch and "by_start_sequence", at Start, for nats.go's ordered
// consumer made again.
type consumerCreate struct {
	At     time.Time
	Policy string
	Start  uint64
}

// verifyCreatesOf subscribes, on conn, to every consumer create of the CI bucket's stream that the
// account conn is in sends, before anything it counts is sent, and returns the reading of those of
// a watch of the verify requests, in the order the server took them.
func verifyCreatesOf(t *testing.T, conn *natsgo.Conn) func() []consumerCreate {
	t.Helper()
	filter := ".$KV." + bus.CIStateBucket + "." + verifyRequestKeys
	var mu sync.Mutex
	var creates []consumerCreate
	sub, err := conn.Subscribe("$JS.API.CONSUMER.CREATE.KV_"+bus.CIStateBucket+".>", func(msg *natsgo.Msg) {
		if !strings.HasSuffix(msg.Subject, filter) {
			return
		}
		var request struct {
			Config struct {
				DeliverPolicy string `json:"deliver_policy"`
				OptStartSeq   uint64 `json:"opt_start_seq"`
			} `json:"config"`
		}
		create := consumerCreate{At: time.Now(), Policy: "unread"}
		if json.Unmarshal(msg.Data, &request) == nil {
			create.Policy, create.Start = request.Config.DeliverPolicy, request.Config.OptStartSeq
		}
		mu.Lock()
		defer mu.Unlock()
		creates = append(creates, create)
	})
	if err != nil {
		t.Fatalf("subscribe to the CI bucket's consumer creates: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to the consumer creates: %v", err)
	}
	return func() []consumerCreate {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(creates)
	}
}

// A read of the verify requests whose server sends the client nothing -- no record and no idle
// heartbeat -- costs one consumer create, and the next one comes only with the re-read the watch's
// backoff arms. nats.go makes an ordered consumer again at each check of its heartbeats that heard
// nothing, every 10 s, from the stream's first sequence while it has delivered no record: a walk of
// the bucket whole that the backoff would not hold back, unless the watch stops the read first,
// within verifyScanIdle, 2 s before nats.go's first check. That span is a wall-clock bound, so the
// test runs on the real clock, as the package's tests run, one at a time.
//
// Meanwhile the verify loop lists the requests every second, as it does every 5 s in production:
// were that stop the watcher's end, a listing would make the watcher again at once, a create before
// the re-read's.
func TestAStalledVerifyReadMakesNoConsumerUntilItsReread(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openVerifyingStore(t, conn)
	putStalledRequest(t, conn)
	creates := verifyCreatesOf(t, conn)

	relayed := testnats.Connect(t, droppingDeliveries(t, testnats.URL(t)))
	t.Cleanup(relayed.Close)
	base := dispatchWriter(t, relayed).store.kv()
	watches := &watchTimes{KeyValue: base.WatchHandle()}
	handle := bus.NewKeyValue(base.Legacy(), watches, base.Streams())
	requests := NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})

	// followed says a listing found the copy following: a read completed, so the relay let a record
	// through and no read stalled, and the count below would say nothing.
	var followed atomic.Bool
	done := make(chan struct{})
	var listing sync.WaitGroup
	listing.Go(func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			if _, err := requests.list(ctx, handle); err == nil {
				followed.Store(true)
			}
			cancel()
			select {
			case <-done:
				return
			case <-time.After(time.Second):
			}
		}
	})
	defer listing.Wait()
	defer close(done)

	got := testwait.Until(t, "two consumer creates of a watch of the verify requests", func() ([]consumerCreate, bool) {
		got := creates()
		return got, len(got) >= 2
	})
	if followed.Load() {
		t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (consumer creates %+v)", got)
	}
	at := watches.times()
	if len(at) == 0 {
		t.Fatalf("the server took the consumer creates %+v of a watch of the verify requests, and the watch asked for none through the handle it lists on", got)
	}
	since := func(when time.Time) time.Duration { return when.Sub(at[0]).Round(10 * time.Millisecond) }
	for i, create := range got {
		t.Logf("consumer create %d: %s after the first read's watch, %s from %d", i+1, since(create.At), create.Policy, create.Start)
	}
	for i, when := range at {
		t.Logf("watch %d of the verify requests: %s after the first", i+1, since(when))
	}
	if len(at) < 2 || !got[1].At.After(at[1]) {
		t.Fatalf("the second consumer create of a watch of the verify requests (%s from %d, %s after the first read's watch) came before the re-read's watch (the watcher had asked for %d watches): one create for the stalled read, and the next only with its re-read",
			got[1].Policy, got[1].Start, since(got[1].At), len(at))
	}
}

// stalledRequestSHA is the head of the verify request putStalledRequest writes.
var stalledRequestSHA = strings.Repeat("a", 40)

// putStalledRequest writes a verify request into the CI bucket on conn, so a read's scan has a
// record to wait for, one its server never sends on through droppingDeliveries.
func putStalledRequest(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	bucket, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	request := verifyRequest{Kind: "verify", Owner: "stalled", Repo: "reads", Number: "1", SHA: stalledRequestSHA, Generation: 1}
	value, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("encode the verify request: %v", err)
	}
	if _, err := bucket.Put(verifyKey(request.Owner, request.Repo, request.Number, request.SHA), value); err != nil {
		t.Fatalf("write a verify request: %v", err)
	}
}

// A connection that closes while a re-read waits is found by the next listing whose writer is on
// another connection, as a writer on the bus's replacement of a closed connection is. The watcher
// retired the read it is to re-read, so no subscription's end records the close, and its re-read,
// which would meet the closed connection, comes only once the backoff's wait has passed; the test
// fires no wait. The listing makes the watcher again on its writer's connection, and lists the
// request from a copy that follows the bucket.
func TestAListingRepairsAWatchWhoseConnectionClosedWhileItsRereadWaited(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openVerifyingStore(t, conn)
	putStalledRequest(t, conn)
	relayed := testnats.Connect(t, droppingDeliveries(t, testnats.URL(t)))
	t.Cleanup(relayed.Close)
	waits := &fakeWaits{}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	requests := NewVerifyWatch(logging.New("writer"))
	requests.options = []kvwatch.Option{kvwatch.WithAfterFunc(waits.after), kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0)}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})

	stalled, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if listed, err := requests.list(stalled, dispatchWriter(t, relayed).store.kv()); err == nil {
		t.Fatalf("a listing over a scan that delivers nothing answered %+v, want an error", listed)
	}
	timedOut := waits.idle(t, 1)
	clock.advance(verifyScanIdle)
	timedOut()
	waits.reread(t, 1)
	relayed.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	listed, err := requests.list(ctx, dispatchWriter(t, conn).store.kv())
	if err != nil {
		t.Fatalf("a listing through a writer on another connection, once the watch's connection closed while its re-read waited: %v; want the watch made again there", err)
	}
	if len(listed) != 1 || listed[0].Head.SHA != stalledRequestSHA {
		t.Fatalf("the listing on the new connection answered %+v, want the one request the bucket holds", listed)
	}
}
