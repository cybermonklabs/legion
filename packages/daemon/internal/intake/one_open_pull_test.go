package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const pullReader = "legion-pull-reader"

type pullRig struct {
	proxy  *testnats.CutProxy
	conn   *nats.Conn
	js     jetstream.JetStream
	admin  jetstream.JetStream
	stream jetstream.Stream
}

func newPullRig(t *testing.T, options ...nats.Option) pullRig {
	t.Helper()
	admin := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	proxy := testnats.NewCutProxy(t, strings.TrimPrefix(admin.Conn().ConnectedUrl(), "nats://"))
	conn, err := connectAsTheDaemon(t, proxy, t.Name(), options...)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return pullRig{proxy: proxy, conn: conn, js: js, admin: admin, stream: stream}
}

func connectAsTheDaemon(t *testing.T, proxy *testnats.CutProxy, name string, options ...nats.Option) (*nats.Conn, error) {
	t.Helper()
	conn, err := natsauth.Connect([]string{"nats://" + proxy.Addr}, "", name,
		append(options, natsauth.ReconnectForever(), nats.ReconnectWait(50*time.Millisecond), nats.ReconnectJitter(0, 0))...)
	if err == nil {
		t.Cleanup(conn.Close)
	}
	return conn, err
}

func (r pullRig) breaks(t *testing.T, times int, conns ...*nats.Conn) {
	t.Helper()
	for range times {
		before := make([]uint64, len(conns))
		for i, conn := range conns {
			before[i] = conn.Stats().Reconnects
		}
		r.proxy.Drop()
		for i, conn := range conns {
			testwait.Eventually(t, "the connection back after it broke", func() bool { return conn.IsConnected() && conn.Stats().Reconnects > before[i] })
		}
	}
}

func (r pullRig) consumer(t *testing.T, ackWait time.Duration) jetstream.Consumer {
	t.Helper()
	consumer, err := r.js.CreateConsumer(testwait.Context(t), notificationStream, jetstream.ConsumerConfig{Durable: pullReader, FilterSubject: "notifications.pull.>",
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait})
	if err != nil {
		t.Fatal(err)
	}
	return consumer
}

func (r pullRig) info(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	consumer, err := r.stream.Consumer(testwait.Context(t), pullReader)
	if err != nil {
		t.Fatal(err)
	}
	return consumer.CachedInfo()
}

func (r pullRig) publish(t *testing.T, messages int) {
	t.Helper()
	for i := range messages {
		r.publishOne(t, i)
	}
}

func (r pullRig) publishOne(t *testing.T, i int) {
	t.Helper()
	if _, err := r.admin.Publish(testwait.Context(t), fmt.Sprintf("notifications.pull.%d", i), nil); err != nil {
		t.Fatal(err)
	}
}

func (r pullRig) publishToTheClient(t *testing.T, i int) {
	t.Helper()
	r.reachesTheClient(t, func() { r.publishOne(t, i) })
}

func (r pullRig) reachesTheClient(t *testing.T, send func()) {
	t.Helper()
	before := r.conn.Stats().InMsgs
	send()
	testwait.Eventually(t, "the message in the client", func() bool { return r.conn.Stats().InMsgs > before })
	if err := r.conn.Flush(); err != nil {
		t.Fatal(err)
	}
}

func (r pullRig) deleteReader(t *testing.T) {
	t.Helper()
	if err := r.stream.DeleteConsumer(testwait.Context(t), pullReader); err != nil {
		t.Fatal(err)
	}
}

type sentPulls struct {
	mu       sync.Mutex
	inbox    map[string]int
	consumer map[string]int
}

func (p *sentPulls) sent() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	sent := 0
	for _, n := range p.inbox {
		sent += n
	}
	return sent
}

func (p *sentPulls) readings() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.inbox)
}

func (p *sentPulls) byConsumer() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.consumer)
}

func (r pullRig) pulls(t *testing.T, consumers string) *sentPulls {
	t.Helper()
	asked := &sentPulls{inbox: map[string]int{}, consumer: map[string]int{}}
	const next = "$JS.API.CONSUMER.MSG.NEXT." + notificationStream + "."
	if _, err := r.admin.Conn().Subscribe(next+consumers, func(pull *nats.Msg) {
		asked.mu.Lock()
		defer asked.mu.Unlock()
		asked.inbox[pull.Reply]++
		asked.consumer[strings.TrimPrefix(pull.Subject, next)]++
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.Conn().Flush(); err != nil {
		t.Fatal(err)
	}
	return asked
}

func (r pullRig) read(t *testing.T, consumer jetstream.Consumer, take jetstream.MessageHandler) (stop context.CancelFunc, ended <-chan error) {
	t.Helper()
	stream, err := r.js.Stream(testwait.Context(t), notificationStream)
	if err != nil {
		t.Fatal(err)
	}
	reading, err := consumeOwn(consumer, &fixedNaming{js: r.js, stream: stream}, consumerSpec(&lockedBuffer{}), func(message jetstream.Msg, _ *jetstream.MsgMetadata) { take(message) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- reading.wait(ctx) }()
	t.Cleanup(stop)
	return stop, done
}

func TestEachReaderHasOneOpenPullHoweverOftenItsConnectionBreaks(t *testing.T) {
	t.Parallel()
	for _, names := range []string{"fixed names", "fresh names"} {
		t.Run(names, func(t *testing.T) {
			t.Parallel()
			r := newPullRig(t)
			asked := r.pulls(t, "*")
			migrated := migratedPool(t)
			pool := testpg.ForProject(migrated)
			spec, conns := consumerSpec(&lockedBuffer{}), []*nats.Conn{r.conn}
			if names == "fresh names" {
				cutover(t, migrated, consumernames.CutoverDone)
				spec = freshSpec(t, &lockedBuffer{}, r.js)
				var mu sync.Mutex
				spec.Connect = func(_ context.Context, name string) (*nats.Conn, error) {
					conn, err := connectAsTheDaemon(t, r.proxy, name)
					mu.Lock()
					defer mu.Unlock()
					conns = append(conns, conn)
					return conn, err
				}
			}
			consumers, err := OpenConsumers(testwait.Context(t), r.js, pool, spec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(consumers.Close)
			handoffs, err := OpenHandoffs(testwait.Context(t), r.js, pool, spec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(handoffs.Close)
			ctx, stop := context.WithCancel(context.Background())
			ended := make(chan error, 2)
			go func() { ended <- consumers.Run(ctx) }()
			go func() {
				ended <- handoffs.Run(ctx, func(context.Context, Handoff, []byte) (bool, error) { return false, nil })
			}()
			open := func() map[string]int {
				pulls := map[string]int{}
				listed := r.stream.ListConsumers(testwait.Context(t))
				for info := range listed.Info() {
					pulls[info.Name] = info.NumWaiting
				}
				if err := listed.Err(); err != nil {
					t.Fatal(err)
				}
				return pulls
			}
			oneEach := func() bool {
				pulls := open()
				for _, n := range pulls {
					if n != 1 {
						return false
					}
				}
				return len(pulls) == len(consumers.lanes)+1
			}
			testwait.Eventually(t, "one open pull of each reader at the start", oneEach)
			readers := open()
			for range 4 {
				before := asked.byConsumer()
				r.breaks(t, 1, conns...)
				testwait.Eventually(t, "a new pull of each reader after the break", func() bool {
					now := asked.byConsumer()
					for reader := range readers {
						if now[reader] == before[reader] {
							return false
						}
					}
					return true
				})
			}
			if !testwait.Holds(10*time.Second, 20*time.Millisecond, oneEach) {
				t.Errorf("open pulls after four breaks = %v, want one for each reader", open())
			}
			stop()
			for range 2 {
				if err := testwait.Receive(t, "the readers' end", ended); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestAReaderHandlesOneMessageAtATimeHoweverOftenItsConnectionBreaks(t *testing.T) {
	t.Parallel()
	const messages = 20
	r := newPullRig(t)
	var (
		mu                    sync.Mutex
		handled               = map[string]uint64{}
		inHand, most, pending int
	)
	entered, release := make(chan struct{}), make(chan struct{})
	r.read(t, r.consumer(t, time.Minute), func(message jetstream.Msg) {
		unacknowledged := r.info(t).NumAckPending
		mu.Lock()
		inHand++
		most, pending = max(most, inHand), max(pending, unacknowledged)
		mu.Unlock()
		if message.Subject() == "notifications.pull.0" {
			close(entered)
			<-release
		}
		metadata, err := message.Metadata()
		if err == nil {
			err = message.DoubleAck(testwait.Context(t))
		}
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		inHand--
		handled[message.Subject()] += metadata.NumDelivered
	})
	r.breaks(t, 4, r.conn)
	r.publish(t, messages)
	testwait.Receive(t, "the first message", entered)
	for i := range 3 {
		r.breaks(t, 1, r.conn)
		if testwait.Holds(300*time.Millisecond, 10*time.Millisecond, func() bool { return r.info(t).NumAckPending != 1 }) {
			t.Errorf("%d messages are unacknowledged after break %d with one in hand, want that one", r.info(t).NumAckPending, i+1)
		}
	}
	close(release)
	testwait.Eventually(t, "every message handled", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(handled) == messages
	})
	mu.Lock()
	defer mu.Unlock()
	if most != 1 || pending != 1 {
		t.Errorf("%d messages were in hand at one time and %d unacknowledged, want one of each", most, pending)
	}
	want := map[string]uint64{}
	for i := range messages {
		want[fmt.Sprintf("notifications.pull.%d", i)] = 1
	}
	if !maps.Equal(handled, want) {
		t.Errorf("deliveries handled = %v, want each message once, at its first delivery", handled)
	}
}

type readsWith struct {
	jetstream.Consumer
	options []jetstream.PullConsumeOpt
}

func (c readsWith) Consume(handle jetstream.MessageHandler, options ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	return c.Consumer.Consume(handle, append(options, c.options...)...)
}

func TestAMessageThatArrivedBeforeTheBreakIsHandledOnceAtItsFirstDelivery(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	deliveries := make(chan string, 4)
	twoAtOnce := readsWith{r.consumer(t, time.Minute), []jetstream.PullConsumeOpt{jetstream.PullMaxMessages(2)}}
	r.publish(t, 1)
	r.read(t, twoAtOnce, func(message jetstream.Msg) {
		metadata, err := message.Metadata()
		if err != nil {
			t.Error(err)
			return
		}
		if message.Subject() == "notifications.pull.0" && metadata.NumDelivered == 1 {
			close(entered)
			<-release
		}
		if err := message.DoubleAck(testwait.Context(t)); err != nil {
			t.Error(err)
		}
		deliveries <- fmt.Sprintf("%s, delivery %d", message.Subject(), metadata.NumDelivered)
	})
	testwait.Receive(t, "the first message", entered)
	r.publishToTheClient(t, 1)
	r.breaks(t, 1, r.conn)
	close(release)
	for i := range 2 {
		if got, want := testwait.Receive(t, "a handled message", deliveries), fmt.Sprintf("notifications.pull.%d, delivery 1", i); got != want {
			t.Errorf("handled %q, want %q", got, want)
		}
	}
	if info := r.info(t); info.NumAckPending != 0 || info.NumRedelivered != 0 || len(deliveries) != 0 {
		t.Errorf("%d messages are unacknowledged, %d redelivered and %d handled again, want none", info.NumAckPending, info.NumRedelivered, len(deliveries))
	}
}

type gate struct {
	mu   sync.Mutex
	shut bool
	open *sync.Cond
}

func newGate() *gate {
	g := &gate{}
	g.open = sync.NewCond(&g.mu)
	return g
}

func (g *gate) set(shut bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shut = shut
	g.open.Broadcast()
}

func (g *gate) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	return gatedConn{conn, g}, err
}

type gatedConn struct {
	net.Conn
	gate *gate
}

func (c gatedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.gate.mu.Lock()
	defer c.gate.mu.Unlock()
	for c.gate.shut {
		c.gate.open.Wait()
	}
	return n, err
}

func TestAReaderHasOneOpenPullAfterItMissedTheHubsHeartbeats(t *testing.T) {
	t.Parallel()
	const heartbeat = 500 * time.Millisecond
	g := newGate()
	r := newPullRig(t, nats.SetCustomDialer(g))
	t.Cleanup(func() { g.set(false) })
	asked := r.pulls(t, pullReader)
	r.read(t, readsWith{r.consumer(t, time.Minute), []jetstream.PullConsumeOpt{jetstream.PullHeartbeat(heartbeat)}}, func(jetstream.Msg) {})
	testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
	before := asked.sent()
	testwait.Eventually(t, "a new pull after missed heartbeats", func() bool {
		g.set(true)
		defer g.set(false)
		return testwait.Holds(3*heartbeat, heartbeat/10, func() bool { return asked.sent() > before })
	})
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return asked.readings() > 1 && r.info(t).NumWaiting == 1 }) {
		t.Errorf("%d pulls are open after missed heartbeats, of %d readings, want one open pull, of a second reading", r.info(t).NumWaiting, asked.readings())
	}
}

func TestAReaderHasOneOpenPullAfterABreakInAMessageLongerThanItsPull(t *testing.T) {
	t.Parallel()
	const expiry = time.Second
	r := newPullRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	acknowledged := make(chan error, 1)
	r.read(t, readsWith{r.consumer(t, time.Minute), []jetstream.PullConsumeOpt{jetstream.PullExpiry(expiry), jetstream.PullHeartbeat(expiry / 2)}}, func(message jetstream.Msg) {
		close(entered)
		<-release
		acknowledged <- message.DoubleAck(testwait.Context(t))
	})
	r.publish(t, 1)
	testwait.Receive(t, "the message", entered)
	r.breaks(t, 1, r.conn)
	if testwait.Holds(5*expiry/2, expiry/20, func() bool { return r.info(t).NumWaiting > 0 }) {
		t.Error("a pull is open while a message is in hand, want none")
	}
	close(release)
	if err := testwait.Receive(t, "the acknowledgement", acknowledged); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the next pull", func() bool { return r.info(t).NumWaiting > 0 })
	if testwait.Holds(3*expiry/2, expiry/50, func() bool { return r.info(t).NumWaiting > 1 }) {
		t.Errorf("%d pulls are open after the message, want one", r.info(t).NumWaiting)
	}
}

func TestAReaderSendsOnePullAfterALongOutage(t *testing.T) {
	t.Parallel()
	const heartbeat = 500 * time.Millisecond
	r := newPullRig(t)
	asked := r.pulls(t, pullReader)
	r.read(t, readsWith{r.consumer(t, time.Minute), []jetstream.PullConsumeOpt{jetstream.PullHeartbeat(heartbeat)}}, func(jetstream.Msg) {})
	testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
	before, reports := asked.sent(), r.conn.StatusChanged(nats.RECONNECTING)
	r.proxy.Cut()
	testwait.Eventually(t, "the connection cut", r.conn.IsReconnecting)
	if testwait.Holds(5*heartbeat, heartbeat, r.conn.IsConnected) {
		t.Fatal("the connection came back while the hub was away")
	}
	if len(reports) < 3 {
		t.Fatalf("the client reported the break %d times, want once and again for each failed attempt", len(reports))
	}
	r.proxy.Restore()
	testwait.Eventually(t, "the new pull", func() bool { return asked.sent() > before })
	if testwait.Holds(heartbeat, heartbeat/50, func() bool { return asked.sent() > before+1 }) {
		t.Errorf("the reader sent %d pulls after the outage, want one", asked.sent()-before)
	}
}

func TestAReaderReadsOnWhenItsConnectionBreaksInAMessageWithAPin(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	handled := make(chan string, 2)
	_, ended := r.read(t, r.consumer(t, time.Minute), func(message jetstream.Msg) {
		if message.Subject() == "notifications.pull.pinned" {
			close(entered)
			<-release
		}
		if err := message.DoubleAck(testwait.Context(t)); err != nil {
			t.Error(err)
		}
		handled <- message.Subject()
	})
	if _, err := r.admin.PublishMsg(testwait.Context(t), &nats.Msg{Subject: "notifications.pull.pinned", Header: nats.Header{pinHeader: {"x"}}}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the message with a pin", entered)
	r.breaks(t, 1, r.conn)
	close(release)
	r.publish(t, 1)
	for _, want := range []string{"notifications.pull.pinned", "notifications.pull.0"} {
		select {
		case got := <-handled:
			if got != want {
				t.Fatalf("handled %s, want %s", got, want)
			}
		case err := <-ended:
			t.Fatalf("the reader ended with %v before it handled %s", err, want)
		}
	}
}

func TestAReaderStopsWhileItsConnectionIsAway(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("a message in hand %t", held), func(t *testing.T) {
			t.Parallel()
			r := newPullRig(t)
			entered, release := make(chan string, 2), make(chan struct{})
			twoAtOnce := readsWith{r.consumer(t, time.Minute), []jetstream.PullConsumeOpt{jetstream.PullMaxMessages(2)}}
			stop, ended := r.read(t, twoAtOnce, func(message jetstream.Msg) {
				entered <- message.Subject()
				<-release
			})
			testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
			if held {
				r.publish(t, 1)
				testwait.Receive(t, "the first message", entered)
				r.publishToTheClient(t, 1)
			}
			r.proxy.Cut()
			testwait.Eventually(t, "the connection cut", r.conn.IsReconnecting)
			stop()
			if held && testwait.Holds(300*time.Millisecond, 10*time.Millisecond, func() bool { return len(ended) > 0 }) {
				t.Error("the reader ended while a message was in hand, want its end first")
			}
			close(release)
			select {
			case err := <-ended:
				if err != nil {
					t.Errorf("a reader stopped while its connection is away ended with %v, want no error", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("the reader still runs 5 s after its stop, want its end without a wait for the hub")
			}
			if testwait.Holds(300*time.Millisecond, 10*time.Millisecond, func() bool { return len(entered) > 0 }) {
				t.Errorf("the reader began %s after its stop, want no message begun", <-entered)
			}
		})
	}
}

func TestAReadersUnexpectedEndIsAnErrorAlsoAfterItsConnectionBroke(t *testing.T) {
	t.Parallel()
	const stopped = pullReader + " stopped unexpectedly"
	for end, c := range map[string]struct {
		held bool
		act  func(*testing.T, pullRig)
		want string
	}{
		"its consumer is deleted": {act: func(t *testing.T, r pullRig) { r.deleteReader(t) }, want: stopped},
		"its connection is closed while it is away": {act: func(t *testing.T, r pullRig) {
			r.proxy.Cut()
			testwait.Eventually(t, "the connection cut", r.conn.IsReconnecting)
			r.conn.Close()
		}, want: stopped},
		"its consumer is deleted while its connection is away": {act: func(t *testing.T, r pullRig) {
			r.proxy.Cut()
			testwait.Eventually(t, "the connection cut", r.conn.IsReconnecting)
			r.deleteReader(t)
			r.proxy.Restore()
		}, want: jetstream.ErrConsumerNotFound.Error()},
		"its connection breaks after the notice of a deletion came in behind a message in hand": {held: true, act: func(t *testing.T, r pullRig) {
			r.reachesTheClient(t, func() { r.deleteReader(t) })
			r.breaks(t, 1, r.conn)
		}, want: jetstream.ErrConsumerNotFound.Error()},
	} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			r := newPullRig(t)
			asked := r.pulls(t, pullReader)
			entered, release := make(chan struct{}), make(chan struct{})
			twoAtOnce := readsWith{r.consumer(t, time.Minute), []jetstream.PullConsumeOpt{jetstream.PullMaxMessages(2)}}
			_, ended := r.read(t, twoAtOnce, func(jetstream.Msg) {
				close(entered)
				<-release
			})
			testwait.Eventually(t, "the first pull", func() bool { return asked.sent() == 1 })
			r.breaks(t, 1, r.conn)
			testwait.Eventually(t, "the pull of the new reading", func() bool { return asked.sent() == 2 && r.info(t).NumWaiting > 0 })
			if c.held {
				r.publish(t, 1)
				testwait.Receive(t, "the message", entered)
			}
			c.act(t, r)
			close(release)
			err := testwait.Receive(t, "the reader's end", ended)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the reader ended with %v, want an error that holds %q", err, c.want)
			}
		})
	}
}

type closedAtStop struct{ jetstream.Consumer }

func (c closedAtStop) Consume(handle jetstream.MessageHandler, options ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	consuming, err := c.Consumer.Consume(handle, options...)
	return stopsClosed{consuming}, err
}

type stopsClosed struct{ jetstream.ConsumeContext }

func (c stopsClosed) Stop() {
	c.ConsumeContext.Stop()
	testwait.Holds(10*time.Second, time.Millisecond, func() bool {
		select {
		case <-c.Closed():
			return true
		default:
			return false
		}
	})
}

func TestAStoppedReaderEndsOnceItsMessageInHandIsHandled(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	stop, ended := r.read(t, closedAtStop{r.consumer(t, time.Minute)}, func(jetstream.Msg) {
		close(entered)
		<-release
	})
	r.publish(t, 1)
	testwait.Receive(t, "the message", entered)
	stop()
	early := testwait.Holds(300*time.Millisecond, 10*time.Millisecond, func() bool { return len(ended) > 0 })
	close(release)
	if err := testwait.Receive(t, "the reader's end", ended); err != nil || early {
		t.Errorf("the stopped reader ended with %v, before its message was handled: %t; want no error, after it", err, early)
	}
}

func TestAReaderOfAClosedFreshConnectionEndsAndOpensNone(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	physical := consumernames.FreshName(pullReader)
	consumer, err := r.js.CreateConsumer(testwait.Context(t), notificationStream, jetstream.ConsumerConfig{Durable: physical, AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	names := &durableNames{connect: func(context.Context, string) (*nats.Conn, error) {
		t.Error("the reader opened a new connection")
		return nil, nats.ErrNoServers
	}}
	if _, err := consumeOwn(consumer, names, consumerSpec(&lockedBuffer{}), nil); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Errorf("a reading began with %v, want %v", err, nats.ErrConnectionClosed)
	}
	if _, err := lookUpAgain(testwait.Context(t), names, physical, slog.New(slog.DiscardHandler)); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Errorf("the lookup before a new reading ended with %v, want %v", err, nats.ErrConnectionClosed)
	}
}
