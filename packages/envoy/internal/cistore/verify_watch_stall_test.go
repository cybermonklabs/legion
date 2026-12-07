package cistore

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"runtime/debug"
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

// watchCount is a bucket's jetstream handle that counts the watches asked of it, of one key pattern
// (Watch) or of several (WatchFiltered, which bus.KeyValue.WatchKeysAndBarrier calls for the verify
// keys and the read barrier's key), and how many of them have been stopped.
type watchCount struct {
	jetstream.KeyValue
	asked   atomic.Int32
	mu      sync.Mutex
	stopped int
}

func (w *watchCount) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return w.counted(func() (jetstream.KeyWatcher, error) { return w.KeyValue.Watch(ctx, keys, opts...) })
}

func (w *watchCount) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return w.counted(func() (jetstream.KeyWatcher, error) { return w.KeyValue.WatchFiltered(ctx, keys, opts...) })
}

// counted counts a watch asked for, makes it with watch, and answers its watcher with a Stop that
// is counted once it returns.
func (w *watchCount) counted(watch func() (jetstream.KeyWatcher, error)) (jetstream.KeyWatcher, error) {
	w.asked.Add(1)
	watcher, err := watch()
	if err != nil {
		return nil, err
	}
	return &countedWatcher{
		KeyWatcher: watcher,
		onStop: func() {
			w.mu.Lock()
			w.stopped++
			w.mu.Unlock()
		},
	}, nil
}

// count is how many watches were asked for.
func (w *watchCount) count() int { return int(w.asked.Load()) }

// waitStopped waits until at least n watches created through w have finished Stop.
func (w *watchCount) waitStopped(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d watch(es) stopped", n), func() (int, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.stopped, w.stopped >= n
	})
}

// countedWatcher notifies onStop once when Stop returns.
type countedWatcher struct {
	jetstream.KeyWatcher
	once   sync.Once
	onStop func()
}

func (w *countedWatcher) Stop() error {
	err := w.KeyWatcher.Stop()
	w.once.Do(w.onStop)
	return err
}

// observeDoneCtx wraps a context and closes entered the first time Done is called or markEntered
// runs, so a test can observe when a call has reached a wait on the context.
type observeDoneCtx struct {
	context.Context
	once    sync.Once
	entered chan struct{}
}

func (c *observeDoneCtx) markEntered() {
	c.once.Do(func() { close(c.entered) })
}

func (c *observeDoneCtx) Done() <-chan struct{} {
	c.markEntered()
	return c.Context.Done()
}

// natsGoModule, natsGoVersion and natsFirstHeartbeatCheck name the nats.go dependency version and
// when nats.go first checks an ordered consumer's idle heartbeats after its create: two 5 s
// heartbeat intervals (nats.go v1.55.0 js.go, orderedHeartbeatsInterval and hbcThresh). A check
// that heard nothing makes the consumer again from the record after the last one delivered, which
// is the stream's first sequence for a read that delivered none.
const (
	natsGoModule            = "github.com/nats-io/nats.go"
	natsGoVersion           = "v1.55.0"
	natsFirstHeartbeatCheck = 10 * time.Second
)

// assertNatsGoHeartbeatBound checks that kvwatch.BackoffScanIdleTimeout is shorter than nats.go's
// first ordered-consumer heartbeat check, and that the binary links the nats.go version that check
// was read from so a dependency bump is made to re-read it.
func assertNatsGoHeartbeatBound(t *testing.T) {
	t.Helper()
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("debug.ReadBuildInfo returned no build info to check github.com/nats-io/nats.go version")
	}
	found := ""
	for _, dep := range info.Deps {
		if dep.Path == natsGoModule {
			found = dep.Version
			if dep.Replace != nil {
				found = dep.Replace.Path + " " + dep.Replace.Version
			}
			break
		}
	}
	if found != natsGoVersion {
		t.Fatalf("dependency %s is %q, not %s from which natsFirstHeartbeatCheck (%v) was read; re-read orderedHeartbeatsInterval and hbcThresh in nats.go js.go and update natsGoVersion and natsFirstHeartbeatCheck",
			natsGoModule, found, natsGoVersion, natsFirstHeartbeatCheck)
	}
	if kvwatch.BackoffScanIdleTimeout >= natsFirstHeartbeatCheck {
		t.Fatalf("kvwatch.BackoffScanIdleTimeout (%v) is not shorter than nats.go's first ordered-consumer heartbeat check (%v): nats.go would remake a stalled read's consumer from the stream's first sequence before the watcher retires it",
			kvwatch.BackoffScanIdleTimeout, natsFirstHeartbeatCheck)
	}
}

// A read of the verify requests whose server sends the client nothing -- no record and no idle
// heartbeat -- costs one consumer create, and the next one comes only with the re-read the watch's
// backoff arms. nats.go makes an ordered consumer again at each check of its heartbeats that heard
// nothing, every 10 s (natsFirstHeartbeatCheck), by start sequence from the stream's first
// sequence while it has delivered no record: a walk of the bucket whole that the backoff would not
// hold back, unless the watch retires the read first, within kvwatch.BackoffScanIdleTimeout.
//
// The watcher's scan idle wait and re-read wait run on the test's fake waits and fake clock, so
// the test retires the first read and fires its re-read itself without waiting out the wall-clock
// spans. It asserts the time bound directly -- kvwatch.BackoffScanIdleTimeout under
// natsFirstHeartbeatCheck, verified against the linked nats.go version -- and proves through the
// dropping relay that: (a) the first two consumer creates of the verify requests both start
// last_per_subject; (b) the second create comes from the watcher's re-read, not from a listing
// made after the retire and before the re-read (were the retire the watcher's end, that listing
// would repair it at once on a new handle the watcher's own handle never sees); and (c) no listing
// found the copy following its bucket, so the read did stall.
func TestAStalledVerifyReadMakesNoConsumerUntilItsReread(t *testing.T) {
	assertNatsGoHeartbeatBound(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), stalledRequestSHA)
	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	// verifySubject is the verify keys' filter subject. A watch of the verify requests filters to it
	// and to the read barrier's key (bus.KeyValue.WatchKeysAndBarrier), so its create carries both
	// as its filter subjects, and the subject the create is sent on names neither. The listener's
	// watch of every key filters to `$KV.<bucket>.>` alone, so no create of it matches.
	verifySubject := testnats.KVSubject(bus.CIStateBucket, verifyRequestKeys)

	relayed := testnats.Connect(t, droppingDeliveries(t, testnats.URL(t)))
	t.Cleanup(relayed.Close)
	base := dispatchWriter(t, relayed).store.kv()
	watches := &watchCount{KeyValue: base.WatchHandle()}
	handle := bus.NewKeyValue(base.Legacy(), watches, base.Streams())
	waits := &fakeWaits{}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	requests := newVerifyWatch(t)
	// repaired says a listing repaired the watcher: of list's calls, only repair reads the watch's
	// clock (VerifyWatch.clock) before a read follows, and no read follows here, so a call of now
	// below is a repair, the defect the listing between the retire and the re-read looks for.
	var repaired atomic.Bool
	requests.now = func() time.Time {
		repaired.Store(true)
		return clock.Now()
	}
	requests.options = append(waits.options(), kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0))

	var seen []testnats.ConsumerCreate
	takeCreates := func() int {
		for _, create := range creates.Take(t) {
			if create.FilterSubject == verifySubject || slices.Contains(create.FilterSubjects, verifySubject) {
				seen = append(seen, create)
			}
		}
		return len(seen)
	}

	firstCtx, cancelFirst := context.WithCancel(testwait.Context(t))
	defer cancelFirst()
	firstDone := make(chan listAnswer, 1)
	go func() {
		listed, err := requests.list(firstCtx, handle)
		firstDone <- listAnswer{listed: listed, err: err}
	}()
	timedOut := waits.idle(t, 1)
	if timedOut.d != kvwatch.BackoffScanIdleTimeout {
		t.Fatalf("the stalled read armed a %v scan idle wait, want kvwatch.BackoffScanIdleTimeout (%v)", timedOut.d, kvwatch.BackoffScanIdleTimeout)
	}
	testwait.Until(t, "the first consumer create of a watch of the verify requests", func() (int, bool) {
		n := takeCreates()
		return n, n >= 1
	})
	if err := relayed.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the relayed connection after the first consumer create: %v", err)
	}
	cancelFirst()
	if got := testwait.Receive(t, "the first listing over the stalled read to return", firstDone); got.err == nil {
		t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (listed %+v, consumer creates %+v)", got.listed, seen)
	}

	clock.advance(timedOut.d)
	timedOut.fire()
	reread := testwait.Until(t, "re-read 1's wait", func() (fakeWait, bool) {
		if requests.watcher.Following() {
			t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (consumer creates %+v)", seen)
		}
		waits.mu.Lock()
		defer waits.mu.Unlock()
		if len(waits.rereads) < 1 {
			return fakeWait{}, false
		}
		return waits.rereads[0], true
	})
	watches.waitStopped(t, 1)

	// A listing after the retire and before the re-read stands for the verify loop's listings:
	// were the retire the watcher's end, this listing would repair it at once and create a
	// consumer before the re-read's watch. If a defect triggers repair, wait for that repair's
	// read to arm its idle wait before cancelling so its consumer create reaches the server.
	repaired.Store(false)
	betweenBase, cancelBetween := context.WithCancel(testwait.Context(t))
	defer cancelBetween()
	betweenCtx := &observeDoneCtx{Context: betweenBase, entered: make(chan struct{})}
	betweenDone := make(chan listAnswer, 1)
	go func() {
		defer betweenCtx.markEntered()
		listed, err := requests.list(betweenCtx, handle)
		betweenDone <- listAnswer{listed: listed, err: err}
	}()
	testwait.Receive(t, "the listing while the re-read waits to check the watcher", betweenCtx.entered)
	if repaired.Load() {
		testwait.Until(t, "the repair's read to arm its scan idle wait", func() (int, bool) {
			waits.mu.Lock()
			n := len(waits.idles)
			waits.mu.Unlock()
			return n, n >= 2 || len(betweenDone) > 0
		})
	}
	cancelBetween()
	if got := testwait.Receive(t, "the listing while the re-read waits to return", betweenDone); got.err == nil {
		t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (listed %+v, consumer creates %+v)", got.listed, seen)
	}

	reread.fire()
	// asked is how many watches the watcher had asked of its own handle when the second create of a
	// watch of the verify requests was read: the re-read's watch is asked before its create is sent.
	asked := 0
	testwait.Until(t, "two consumer creates of a watch of the verify requests", func() (int, bool) {
		n := takeCreates()
		asked = watches.count()
		return n, n >= 2
	})
	if err := relayed.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the relayed connection after the second consumer create: %v", err)
	}
	if requests.watcher.Following() {
		t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (consumer creates %+v)", seen)
	}
	for i, create := range seen {
		t.Logf("consumer create %d of a watch of the verify requests: %s from %d", i+1, create.DeliverPolicy, create.OptStartSeq)
	}
	for _, create := range seen[:2] {
		if create.DeliverPolicy != "last_per_subject" {
			t.Fatalf("a consumer create of a watch of the verify requests starts %s from %d: nats.go made the stalled read's consumer again, a walk from the stream's first sequence that the backoff does not hold back (creates %+v)", create.DeliverPolicy, create.OptStartSeq, seen)
		}
	}
	if asked < 2 {
		t.Fatalf("the second consumer create of a watch of the verify requests came when the watcher had asked its own handle for %d watches: a new watch made by no re-read, a listing's repair of a watcher it read as ended (creates %+v)", asked, seen)
	}
}

// stalledRequestSHA is the head of the verify request the stall tests write (writeVerifyRequest),
// so a read's scan has a record to wait for, one its server never sends on through
// droppingDeliveries.
var stalledRequestSHA = strings.Repeat("a", 40)

// A connection that closes while a re-read waits is found by the next listing: the watcher retired
// the read it is to re-read, so no subscription's end records the close, and its re-read, which
// would meet the closed connection, comes only once the backoff's wait has passed; the test fires
// no wait. The watcher says it needs a read (kvwatch.Watcher.NeedsRead), so a listing through a
// writer on the bus's replacement of the connection makes it again there, and lists the request
// from a copy that follows the bucket.
func TestAListingRepairsAWatchWhoseConnectionClosedWhileItsRereadWaited(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), stalledRequestSHA)
	relayed := testnats.Connect(t, droppingDeliveries(t, testnats.URL(t)))
	t.Cleanup(relayed.Close)
	waits := &fakeWaits{}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	requests := newVerifyWatch(t)
	requests.options = append(waits.options(), kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0))

	timedOut := listWhileStalled(t, requests, dispatchWriter(t, relayed).store.kv(), waits)
	clock.advance(timedOut.d)
	timedOut.fire()
	waits.reread(t, 1)
	relayed.Close()

	listed, err := requests.list(testwait.Context(t), dispatchWriter(t, conn).store.kv())
	if err != nil {
		t.Fatalf("a listing through a writer on another connection, once the watch's connection closed while its re-read waited: %v; want the watch made again there", err)
	}
	if len(listed) != 1 || listed[0].Head.SHA != stalledRequestSHA {
		t.Fatalf("the listing on the new connection answered %+v, want the one request the bucket holds", listed)
	}
}
