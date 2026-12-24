package api

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// deliveryEpoch is the moment every live delivery test's delivery clock starts at.
var deliveryEpoch = time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)

// deliveryRig is a live socket rig whose broker times its deliveries (events.LiveDelivery) on a
// fake clock that moves only when the test moves it, with one issue its events are written on.
type deliveryRig struct {
	*liveSocketRig
	delivery *events.LiveDelivery
	registry *metrics.Registry
	clock    *clocktest.Fake
	key      string
}

// newDeliveryRig is the rig at at, with an issue of its own: one a project LIVE holds, made unless
// options names a store another rig already made it on.
func newDeliveryRig(t *testing.T, options testServerOptions, at time.Time) deliveryRig {
	t.Helper()
	shared := options.store != nil
	rig := newLiveSocketRig(t, options, nil)
	clock := clocktest.New(at)
	registry := metrics.New()
	delivery := events.NewLiveDelivery(registry, clock)
	rig.served.deps.Events.TimeDelivery(delivery)
	key := "LIVE-1"
	if !shared {
		key = createPlainIssue(t, rig.handler, "LIVE")
	}
	return deliveryRig{liveSocketRig: rig, delivery: delivery, registry: registry, clock: clock, key: key}
}

// sendStamps runs the rig's sender of commit stamps on its own database until the test ends.
func (rig deliveryRig) sendStamps(t *testing.T, exec func(ctx context.Context, payloads []string) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.delivery.SendCommits(ctx, exec)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
}

// listenStamps runs the rig's stamp listener on its own database until the test ends: a LISTEN on
// store.CommitsChannel whose every notification the rig's delivery hears, as cmd/dispatch holds
// one.
func (rig deliveryRig) listenStamps(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&pglisten.Listener{Owner: "dispatch", Dial: rig.database.Pool.Listener, Channels: []string{store.CommitsChannel}, OnNotify: rig.delivery.Heard}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
}

// socketSeries is the socket path of the rig's live delivery series: its count, its sum and its
// cumulative count at each bound.
func socketSeries(t *testing.T, registry *metrics.Registry) (int64, float64, map[string]int64) {
	t.Helper()
	var count int64
	var sum float64
	buckets := map[string]int64{}
	for line := range strings.SplitSeq(string(registry.Text(events.LiveDeliveryMetric)), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 || !strings.Contains(line, `path="socket"`) {
			continue
		}
		name, value := line[:cut], line[cut+1:]
		switch {
		case strings.HasPrefix(name, events.LiveDeliveryMetric+"_bucket"):
			bound := name[strings.Index(name, `le="`)+4 : len(name)-2]
			buckets[bound], _ = strconv.ParseInt(value, 10, 64)
		case strings.HasPrefix(name, events.LiveDeliveryMetric+"_count"):
			count, _ = strconv.ParseInt(value, 10, 64)
		case strings.HasPrefix(name, events.LiveDeliveryMetric+"_sum"):
			sum, _ = strconv.ParseFloat(value, 64)
		}
	}
	return count, sum, buckets
}

// awaitSocketObservations waits until the socket path holds want observations and answers its sum
// and buckets.
func awaitSocketObservations(t *testing.T, registry *metrics.Registry, want int64) (float64, map[string]int64) {
	t.Helper()
	var sum float64
	var buckets map[string]int64
	testwait.Until(t, "the socket path to hold "+strconv.FormatInt(want, 10)+" observations", func() (int64, bool) {
		var count int64
		count, sum, buckets = socketSeries(t, registry)
		return count, count == want
	})
	return sum, buckets
}

// message is a message event on the rig's issue, as a route writes one.
func (rig deliveryRig) message(body string) model.Event {
	return messageOn(rig.key, body)
}

// messageOn is a message event on issue key.
func messageOn(key, body string) model.Event {
	return model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: body},
	}
}

// begin opens a write transaction of the rig's database, rolled back at the test's end unless it
// committed.
func (rig deliveryRig) begin(t *testing.T) pgx.Tx {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// appendIn appends event in tx through the server's broker.
func (rig deliveryRig) appendIn(t *testing.T, tx pgx.Tx, event model.Event) model.Event {
	t.Helper()
	appended, err := rig.served.deps.Events.Append(context.Background(), tx, event)
	if err != nil {
		t.Fatalf("append %s: %v", event.Type, err)
	}
	return appended
}

// commitAndPublish commits tx, whose answered COMMIT is the moment the broker stamps its events,
// and hands them to the broker, as a route does once its Commit returned.
func (rig deliveryRig) commitAndPublish(t *testing.T, tx pgx.Tx, appended ...model.Event) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	rig.served.deps.Events.Publish(appended...)
}

// subscribed is a socket of alice's page, which names its build as a signed-in page must,
// subscribed to the event feed from where the relay stands.
func (rig deliveryRig) subscribed(t *testing.T) *socketClient {
	t.Helper()
	client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice")).read()
	subscribeEvents(t, client, "feed", nil)
	return client
}

// heldReads holds the relay's reads while held is set, until release closes.
type heldReads struct {
	held    atomic.Bool
	release chan struct{}
}

func holdDeliveryRelayReads(rig deliveryRig) *heldReads {
	held := &heldReads{release: make(chan struct{})}
	rig.served.eventRelay.aroundRead = func() func() {
		if held.held.Load() {
			<-held.release
		}
		return nil
	}
	return held
}

// A fresh frame is timed from its event's commit, on the framing process's clock, once its write
// to the socket returned: a write that waited 2 s before its commit is observed at the 100 ms its
// frame took after the commit; one a second writer's open transaction held back from the relay a
// second after its commit at that second; two sockets that wrote the frame at different moments
// at two observations; a write that failed and a replayed frame at none. Every moment is the fake
// delivery clock's, moved by the test while it holds the relay's reads or a socket's writer.
func TestALiveFrameIsTimedFromItsCommit(t *testing.T) {
	t.Parallel()
	t.Run("a commit after a long transaction is timed from the commit", func(t *testing.T) {
		t.Parallel()
		rig := newDeliveryRig(t, testServerOptions{}, deliveryEpoch)
		reads := holdDeliveryRelayReads(rig)
		client := rig.subscribed(t)
		reads.held.Store(true)
		tx := rig.begin(t)
		event := rig.appendIn(t, tx, rig.message("waited"))
		rig.clock.Advance(2 * time.Second)
		rig.commitAndPublish(t, tx, event)
		rig.clock.Advance(100 * time.Millisecond)
		close(reads.release)
		if frame := eventFeedEvent(t, client, "feed"); frame.ID != strconv.FormatInt(event.ID, 10) {
			t.Fatalf("the feed sent event %s, want %d", frame.ID, event.ID)
		}
		if sum, _ := awaitSocketObservations(t, rig.registry, 1); math.Abs(sum-0.1) > 1e-9 {
			t.Fatalf("the frame was observed at %g s, want the 0.1 s it took after its commit, not the 2.1 s after its transaction began", sum)
		}
	})
	t.Run("a frame another writer held back is timed from its commit", func(t *testing.T) {
		t.Parallel()
		rig := newDeliveryRig(t, testServerOptions{}, deliveryEpoch)
		// On an issue of its own, made before the feed starts: a writer on the rig's issue would wait
		// for the holder's owner lock.
		other := createPlainIssue(t, rig.handler, "HOLD")
		client := rig.subscribed(t)
		holder := rig.begin(t)
		held := rig.appendIn(t, holder, messageOn(other, "holds the horizon"))
		tx := rig.begin(t)
		event := rig.appendIn(t, tx, rig.message("committed first"))
		rig.commitAndPublish(t, tx, event)
		rig.clock.Advance(time.Second)
		rig.commitAndPublish(t, holder, held)
		for _, want := range []int64{held.ID, event.ID} {
			if frame := eventFeedEvent(t, client, "feed"); frame.ID != strconv.FormatInt(want, 10) {
				t.Fatalf("the feed sent event %s, want %d", frame.ID, want)
			}
		}
		sum, buckets := awaitSocketObservations(t, rig.registry, 2)
		if math.Abs(sum-1) > 1e-9 || buckets["0.75"] != 1 || buckets["1"] != 2 {
			t.Fatalf("the two frames summed %g s in buckets %v, want the held-back one at 1 s from its commit and the holder's at 0", sum, buckets)
		}
	})
	t.Run("two sockets that wrote the frame are two observations", func(t *testing.T) {
		t.Parallel()
		rig := newDeliveryRig(t, testServerOptions{}, deliveryEpoch)
		var mu sync.Mutex
		var first *liveSocket
		turns := make(chan struct{}, 16)
		turns <- struct{}{}
		// The gate opens for good as the test ends, before the rig waits for the sockets to close.
		ungated := make(chan struct{})
		testcleanup.Add(t, func() { close(ungated) })
		rig.served.liveWriterBeforePick = func(socket *liveSocket, _ bool) {
			mu.Lock()
			if first == nil {
				first = socket
			}
			gated := socket != first
			mu.Unlock()
			if gated {
				select {
				case <-turns:
				case <-ungated:
				}
			}
		}
		one := rig.subscribed(t)
		// The second socket's writer takes one turn for its events_start, then waits for the next.
		two := rig.subscribed(t)
		tx := rig.begin(t)
		event := rig.appendIn(t, tx, rig.message("two readers"))
		rig.commitAndPublish(t, tx, event)
		eventFeedEvent(t, one, "feed")
		awaitSocketObservations(t, rig.registry, 1)
		rig.clock.Advance(50 * time.Millisecond)
		turns <- struct{}{}
		eventFeedEvent(t, two, "feed")
		if sum, _ := awaitSocketObservations(t, rig.registry, 2); math.Abs(sum-0.05) > 1e-9 {
			t.Fatalf("the two writes summed %g s, want 0 and 0.05 s", sum)
		}
	})
	t.Run("a failed write is not observed", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		delivery := events.NewLiveDelivery(registry, clocktest.New(deliveryEpoch))
		upgraded := make(chan *gws.Conn, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				t.Errorf("upgrade: %v", err)
				return
			}
			upgraded <- conn
		}))
		testcleanup.Add(t, server.Close)
		client, _, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		testcleanup.Add(t, func() { _ = client.Close() })
		conn := testwait.Receive(t, "the server's end of the socket", upgraded)
		socket := newLiveSocket(context.Background(), conn, nil, nil)
		socket.delivery = delivery
		_ = conn.NetConn().Close()
		if socket.writeFrame(context.Background(), liveDeliveredFrame{frame: LiveEventFrame{LiveEventFrame: live.LiveEventFrame{Type: "event", Sub: "feed", ID: "7", Event: []byte(`{}`)}}, event: 7}) {
			t.Fatal("a write on a closed connection reported success")
		}
		if count, _, _ := socketSeries(t, registry); count != 0 || delivery.Waiting() != 0 {
			t.Fatalf("the failed write left %d observations and %d deliveries waiting, want none", count, delivery.Waiting())
		}
	})
	t.Run("a replayed frame is not observed", func(t *testing.T) {
		t.Parallel()
		rig := newDeliveryRig(t, testServerOptions{}, deliveryEpoch)
		tx := rig.begin(t)
		event := rig.appendIn(t, tx, rig.message("before the subscription"))
		rig.commitAndPublish(t, tx, event)
		client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice")).read()
		since := event.ID - 1
		subscribeEvents(t, client, "feed", &since)
		if frame := eventFeedEvent(t, client, "feed"); frame.ID != strconv.FormatInt(event.ID, 10) {
			t.Fatalf("the replay sent event %s, want %d", frame.ID, event.ID)
		}
		if count, _, _ := socketSeries(t, rig.registry); count != 0 || rig.delivery.Waiting() != 0 {
			t.Fatalf("the replayed frame left %d observations and %d deliveries waiting, want none", count, rig.delivery.Waiting())
		}
	})
}

// Two servers on one database: an event committed on the first, which stamps it as its commit is
// answered and sends the stamp on dispatch_event_commits, is framed on a socket of the second,
// which times the frame from the first's commit, on its own clock: 0.3 s, the second's clock
// standing 0.3 s past the first's. The first, which framed nothing, observes nothing. A probe stamp
// sent on the channel first shows the second server's listener is up.
func TestAnEventCommittedOnOneProcessIsTimedWhereItIsFramed(t *testing.T) {
	t.Parallel()
	committing := newDeliveryRig(t, testServerOptions{}, deliveryEpoch)
	committing.sendStamps(t, func(ctx context.Context, payloads []string) error {
		return store.NotifyCommits(ctx, committing.database.Pool, payloads)
	})
	framing := newDeliveryRig(t, testServerOptions{store: storetest.SecondProcess(t, committing.database)}, deliveryEpoch.Add(300*time.Millisecond))
	framing.listenStamps(t)
	framing.delivery.Delivered(events.DeliveredBus, -1, time.Time{}, framing.delivery.Now())
	probe := []string{strconv.FormatInt(deliveryEpoch.UnixMicro(), 10) + ":-1"}
	testwait.Until(t, "the second server to hear a probe stamp", func() (int, bool) {
		if err := store.NotifyCommits(context.Background(), committing.database.Pool, probe); err != nil {
			t.Fatalf("send the probe stamp: %v", err)
		}
		waiting := framing.delivery.Waiting()
		return waiting, waiting == 0
	})
	client := framing.subscribed(t)
	tx := committing.begin(t)
	event := committing.appendIn(t, tx, committing.message("committed on the first"))
	committing.commitAndPublish(t, tx, event)
	for {
		frame := eventFeedEvent(t, client, "feed")
		if frame.ID == strconv.FormatInt(event.ID, 10) {
			break
		}
	}
	if sum, _ := awaitSocketObservations(t, framing.registry, 1); math.Abs(sum-0.3) > 1e-9 {
		t.Fatalf("the second server observed the frame at %g s, want 0.3 s from the first's commit", sum)
	}
	if count, _, _ := socketSeries(t, committing.registry); count != 0 {
		t.Fatalf("the first server, which framed nothing, observed %d socket deliveries", count)
	}
}

// A transaction that rolls back never commits, so its event is stamped by no one and sent in no
// notification, and the relay frames it never: the socket's next frame is the event committed
// after it, and every stamp sent names that one alone.
func TestAStampAfterARollbackIsNeverSent(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t, testServerOptions{}, deliveryEpoch)
	var mu sync.Mutex
	var sent []string
	rig.sendStamps(t, func(_ context.Context, payloads []string) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, payloads...)
		return nil
	})
	client := rig.subscribed(t)
	rolledBack := rig.begin(t)
	lost := rig.appendIn(t, rolledBack, rig.message("rolled back"))
	if err := rolledBack.Rollback(context.Background()); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	tx := rig.begin(t)
	event := rig.appendIn(t, tx, rig.message("committed"))
	rig.commitAndPublish(t, tx, event)
	if frame := eventFeedEvent(t, client, "feed"); frame.ID != strconv.FormatInt(event.ID, 10) {
		t.Fatalf("the feed's next frame is event %s, want the committed %d and never the rolled-back %d", frame.ID, event.ID, lost.ID)
	}
	ids := testwait.Until(t, "the committed event's stamp to be sent", func() ([]string, bool) {
		mu.Lock()
		defer mu.Unlock()
		var ids []string
		for _, payload := range sent {
			for group := range strings.SplitSeq(payload, ";") {
				_, named, _ := strings.Cut(group, ":")
				ids = append(ids, strings.Split(named, ",")...)
			}
		}
		return ids, slices.Contains(ids, strconv.FormatInt(event.ID, 10))
	})
	if slices.Contains(ids, strconv.FormatInt(lost.ID, 10)) {
		t.Fatalf("the stamps sent name %v, the rolled-back event %d among them", ids, lost.ID)
	}
}
