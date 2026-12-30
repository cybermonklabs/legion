package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/testforeigndelivery"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	otherReader    = "a-reader-of-its-own"
	captureProject = "CAPTURE"
)

type daemonReader string

const (
	intakeReader   daemonReader = "the intake"
	handoffsReader daemonReader = "the hand-overs"
)

type ownDeliveriesRig struct {
	pool   *pgxpool.Pool
	js     jetstream.JetStream
	stream jetstream.Stream
	spec   ConsumerSpec
	logs   *lockedBuffer
}

func newOwnDeliveriesRig(t *testing.T, names consumernames.Mode) ownDeliveriesRig {
	t.Helper()
	r := ownDeliveriesRig{pool: migratedPool(t), logs: &lockedBuffer{}}
	if names == consumernames.ModeFresh {
		cutover(t, r.pool, consumernames.CutoverDone)
		r.js, r.stream, _ = freshJetStream(t)
		r.spec = freshSpec(t, r.logs, r.js)
	} else {
		r.js, r.stream = testJetStream(t)
		r.spec = consumerSpec(r.logs)
	}
	r.spec.AckWait = time.Hour
	r.spec.HandoffIssue = func(_ context.Context, _ IssueHint, complete func(error)) bool { complete(nil); return true }
	r.spec.DispatchGap = func() {}
	r.spec.ReadDispatchProjectEvent = func(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
		return rankEvent(id), true, nil
	}
	if _, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{Durable: otherReader, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour}); err != nil {
		t.Fatalf("make %s: %v", otherReader, err)
	}
	return r
}

func (r ownDeliveriesRig) hand(t *testing.T, reader jetstream.Consumer, hand func(testing.TB, *nats.Conn, string, string, string) *testforeigndelivery.Handed) *testforeigndelivery.Handed {
	t.Helper()
	return hand(t, testnats.Connect(t, r.js.Conn().ConnectedUrl()), notificationStream, reader.CachedInfo().Name, otherReader)
}

func rankEvent(id int64) json.RawMessage {
	return fmt.Appendf(nil, `{"id":%d,"type":"project.updated","project":%q,"seq":%[1]d,"payload":{}}`, id, captureProject)
}

func requireLeavesAnothers(t *testing.T, reader daemonReader) {
	t.Helper()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("on %s names", names), func(t *testing.T) {
			t.Parallel()
			r := newOwnDeliveriesRig(t, names)
			const anothers, itsOwn = 1, 2
			r.store(t, reader, anothers, nil)
			started := r.start(t, reader, testforeigndelivery.OnNextPull)
			started.handed.Await(t)
			r.store(t, reader, itsOwn, nil)
			if got := testwait.Receive(t, "a message of the reader's own", started.applied); got != itsOwn {
				t.Errorf("%s applied message %d first, want %d: the other is another consumer's", reader, got, itsOwn)
			}
			started.handed.RequireLeft(t)
			if started.progress != nil {
				testwait.Until(t, "the intake to hold no message: the first is another consumer's", func() ([]uint64, bool) {
					held := heldSequences(started.progress)
					return held, len(held) == 0
				})
			}
			started.handed.RequireOneLine(t, r.logs.String())
		})
	}
}

func TestTheIntakeLeavesWhatAnotherConsumerDelivered(t *testing.T) {
	t.Parallel()
	requireLeavesAnothers(t, intakeReader)
}

func TestTheHandoffsLeaveWhatAnotherConsumerDelivered(t *testing.T) {
	t.Parallel()
	requireLeavesAnothers(t, handoffsReader)
}

type startedReader struct {
	name     string
	progress *consumerProgress
	handed   *testforeigndelivery.Handed
	applied  chan int
	ended    chan error
}

func (r ownDeliveriesRig) store(t *testing.T, reader daemonReader, id int, header nats.Header) {
	t.Helper()
	message := &nats.Msg{Header: header}
	if reader == intakeReader {
		message.Subject = projectEventSubject(captureProject, "project.updated")
		message.Data = envelopeJSON(t, DispatchEventID(int64(id)), "dispatch", string(rankEvent(int64(id))))
	} else {
		session := fmt.Sprintf("ses_%d", id)
		message.Subject, message.Data = listenerwire.LegionHandoffSubject(captureToken, session), handoffJSON(t, captureToken, session)
	}
	if _, err := r.js.PublishMsg(testwait.Context(t), message); err != nil {
		t.Fatalf("publish %s: %v", message.Subject, err)
	}
}

func (r ownDeliveriesRig) start(t *testing.T, reader daemonReader, hand func(testing.TB, *nats.Conn, string, string, string) *testforeigndelivery.Handed) startedReader {
	t.Helper()
	started := startedReader{applied: make(chan int, 8), ended: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if reader == intakeReader {
		consumers := openLagConsumers(t, r.js, r.pool, r.spec)
		t.Cleanup(consumers.Close)
		lane := laneNamed(t, consumers, dispatchConsumerName(r.spec.Project))
		started.name, started.progress = lane.consumer.CachedInfo().Name, lane.progress
		if hand != nil {
			started.handed = r.hand(t, lane.consumer, hand)
		}
		handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
			if rank, ok := fact.(ProjectUpdated); ok {
				started.applied <- int(rank.Seq)
			}
			return Result{}, nil
		})
		if err := consumers.StartDispatch(ctx, handler); err != nil {
			t.Fatalf("StartDispatch: %v", err)
		}
		go func() { started.ended <- consumers.Run(ctx, handler) }()
		return started
	}
	handoffs, err := OpenHandoffs(testwait.Context(t), r.js, testpg.ForProject(r.pool), r.spec)
	if err != nil {
		t.Fatalf("OpenHandoffs: %v", err)
	}
	t.Cleanup(handoffs.Close)
	started.name, started.handed = handoffs.consumer.CachedInfo().Name, r.hand(t, handoffs.consumer, hand)
	go func() {
		started.ended <- handoffs.Run(ctx, func(_ context.Context, handoff Handoff, _ []byte) (bool, error) {
			var id int
			_, err := fmt.Sscanf(handoff.TargetSession, "ses_%d", &id)
			started.applied <- id
			return false, err
		})
	}()
	return started
}

func TestAMessageWithAPinEndsNoReader(t *testing.T) {
	t.Parallel()
	const anothers, first, second = 1, 2, 3
	pin := nats.Header{"Nats-Pin-Id": {"x"}}
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, reader := range []daemonReader{intakeReader, handoffsReader} {
			for _, pinned := range []string{"another consumer's message", "its own message"} {
				t.Run(fmt.Sprintf("%s on %s names, %s", reader, names, pinned), func(t *testing.T) {
					t.Parallel()
					r := newOwnDeliveriesRig(t, names)
					var others, own nats.Header
					if pinned == "its own message" {
						own = pin
					} else {
						others = pin
					}
					r.store(t, reader, anothers, others)
					started := r.start(t, reader, testforeigndelivery.OnNextPull)
					started.handed.Await(t)
					want := []int{second}
					if own != nil {
						r.store(t, reader, first, own)
						want = []int{first, second}
					}
					started.handed.AwaitNewInbox(t)
					r.store(t, reader, second, nil)
					for _, id := range want {
						if got := testwait.Receive(t, "a message of the reader's own", started.applied); got != id {
							t.Fatalf("%s applied message %d, want %d: %v are its own", reader, got, id, want)
						}
					}
					started.handed.RequireLeft(t)
					started.handed.RequireOneLine(t, r.logs.String())
					started.handed.RefusePull(t)
					if err := testwait.Receive(t, "the reader's Run to end on the server's 400", started.ended); err == nil || !strings.Contains(err.Error(), started.name+" stopped unexpectedly") {
						t.Fatalf("Run after the server refused a pull = %v, want an error that says %s stopped unexpectedly", err, started.name)
					}
				})
			}
		}
	}
}

type lineHook struct {
	slog.Handler
	line string
	call func()
}

func (h lineHook) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == h.line {
		h.call()
	}
	return h.Handler.Handle(ctx, record)
}

func TestADeletedConsumerEndsItsReaderAndIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, reader := range []daemonReader{intakeReader, handoffsReader} {
			for _, pinned := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s on %s names, during another consumer's message, which has a pin: %t", reader, names, pinned), func(t *testing.T) {
					t.Parallel()
					r := newOwnDeliveriesRig(t, names)
					name, deleted := make(chan string, 1), make(chan error, 1)
					r.spec.Logger = slog.New(lineHook{Handler: r.spec.Logger.Handler(), line: natsconn.ForeignDeliveryLine, call: func() {
						deleted <- r.stream.DeleteConsumer(testwait.Context(t), <-name)
					}})
					var header nats.Header
					if pinned {
						header = nats.Header{"Nats-Pin-Id": {"x"}}
					}
					r.store(t, reader, 1, header)
					started := r.start(t, reader, testforeigndelivery.OthersOnNextPull)
					name <- started.name
					if err := testwait.Receive(t, "the delete of the reader's consumer", deleted); err != nil {
						t.Fatalf("delete %s: %v", started.name, err)
					}
					if err := testwait.Receive(t, "the reader's Run to end with its consumer", started.ended); err == nil || !strings.Contains(err.Error(), started.name) {
						t.Fatalf("Run after its consumer was deleted = %v, want an error that names %s", err, started.name)
					}
					if _, err := r.stream.Consumer(testwait.Context(t), started.name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
						t.Fatalf("read %s after its reader ended: %v, want %v: nobody made it again", started.name, err, jetstream.ErrConsumerNotFound)
					}
				})
			}
		}
	}
}

// countedLooks is a JetStream that counts the reads of a stream's info. While the intake reads, its
// watcher of stream gaps alone makes them, one for each look.
type countedLooks struct {
	jetstream.JetStream
	read func()
}

func (j countedLooks) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	j.read()
	return j.JetStream.Stream(ctx, name)
}

func TestAForeignSequenceIsNoGapAndHidesNone(t *testing.T) {
	t.Parallel()
	r := newOwnDeliveriesRig(t, consumernames.ModeFixed)
	const foreign = "FOREIGN"
	if _, err := r.js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: foreign, Subjects: []string{"foreign"}, FirstSeq: 1000}); err != nil {
		t.Fatalf("make %s: %v", foreign, err)
	}
	if _, err := r.js.CreateConsumer(testwait.Context(t), foreign, jetstream.ConsumerConfig{Durable: otherReader, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
		t.Fatalf("make %s on %s: %v", otherReader, foreign, err)
	}
	publish(t, r.js, "foreign", []byte("another stream's"))
	var looks atomic.Int64
	looked, reported := make(chan struct{}, 64), make(chan int64, 8)
	r.js = countedLooks{JetStream: r.js, read: func() { looks.Add(1); looked <- struct{}{} }}
	r.spec.DispatchGap = func() { reported <- looks.Load() }
	ignored := make(chan struct{}, 1)
	r.spec.Logger = slog.New(lineHook{Handler: r.spec.Logger.Handler(), line: natsconn.ForeignDeliveryLine, call: func() { ignored <- struct{}{} }})
	conn := testnats.Connect(t, r.js.Conn().ConnectedUrl())
	pulls, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + notificationStream + "." + dispatchConsumerName(r.spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	started := r.start(t, intakeReader, func(_ testing.TB, _ *nats.Conn, _, reader, _ string) *testforeigndelivery.Handed {
		if paused, err := r.stream.PauseConsumer(testwait.Context(t), reader, time.Now().Add(time.Hour)); err != nil || !paused.Paused {
			t.Fatalf("pause %s: %+v, %v", reader, paused, err)
		}
		publish(t, r.js, "notifications.nobody.reads", nil)
		r.store(t, intakeReader, 1, nats.Header{"Nats-Pin-Id": {"x"}})
		lost := publish(t, r.js, "notifications.nobody.reads", nil)
		if err := r.stream.DeleteMsg(testwait.Context(t), lost.Sequence); err != nil {
			t.Fatalf("delete message %d: %v", lost.Sequence, err)
		}
		return nil
	})
	pull, err := pulls.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for the intake's pull: %v", err)
	}
	before := looks.Load()
	for len(looked) > 0 {
		<-looked
	}

	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+foreign+"."+otherReader, pull.Reply, []byte(`{"batch":1}`)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the intake to ignore the other stream's message", ignored)
	if _, err := r.stream.ResumeConsumer(testwait.Context(t), started.name); err != nil {
		t.Fatalf("resume %s: %v", started.name, err)
	}
	if got := testwait.Receive(t, "the first message of the intake's own", started.applied); got != 1 {
		t.Fatalf("the intake applied message %d, want 1", got)
	}
	testwait.Receive(t, "the look at the message before the first own one, which is stored", looked)
	for next := pull; next.Reply == pull.Reply; {
		if next, err = pulls.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("wait for the first pull of the intake's next handle: %v", err)
		}
	}
	r.store(t, intakeReader, 2, nil)
	if look := testwait.Receive(t, "the report of the message that is gone before the second own one", reported) - before; look < 2 {
		t.Fatalf("the intake reported a gap at look %d, before its own message past the lost one was stored: the sequence of another stream is no gap", look)
	}
	if got := testwait.Receive(t, "the second message of the intake's own", started.applied); got != 2 {
		t.Fatalf("the intake applied message %d, want 2", got)
	}
}

func quickHeartbeat(consumer jetstream.Consumer) jetstream.Consumer {
	return readsWith{consumer, []jetstream.PullConsumeOpt{jetstream.PullHeartbeat(500 * time.Millisecond)}}
}

func TestAConsumerDeletedDuringItsOwnMessageEndsItsReader(t *testing.T) {
	t.Parallel()
	r := newOwnDeliveriesRig(t, consumernames.ModeFixed)
	reader, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{Durable: "reader", AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("make the reader's consumer: %v", err)
	}
	r.store(t, intakeReader, 1, nil)
	deleted := make(chan error, 1)
	reading, err := consumeOwn(quickHeartbeat(reader), &fixedNaming{js: r.js, stream: r.stream}, r.spec, func(jetstream.Msg, *jetstream.MsgMetadata) {
		deleted <- r.stream.DeleteConsumer(testwait.Context(t), "reader")
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	t.Cleanup(reading.Stop)
	if err := testwait.Receive(t, "the delete of the reader's consumer", deleted); err != nil {
		t.Fatalf("delete the reader's consumer: %v", err)
	}
	testwait.Receive(t, "the reader to end with its consumer", reading.closed)
	if err := reading.wait(testwait.Context(t)); err == nil || !strings.Contains(err.Error(), "durable consumer reader stopped unexpectedly") {
		t.Fatalf("the reader of a deleted consumer ended with %v, want an error that says it stopped unexpectedly", err)
	}
}

// The answers after the restart are what a server sends for a pull that nobody serves, as while a
// cluster elects the consumer's leader. After two of them the client asks for the consumer.
func TestARestartOfTheServerEndsNoReader(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartInProcess(t)
	connect := func() *nats.Conn {
		return testnats.Connect(t, url, nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))
	}
	js, err := jetstream.New(connect())
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r := ownDeliveriesRig{js: js, spec: consumerSpec(&lockedBuffer{})}
	r.stream = testnats.CreateStream(t, r.js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	reader, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{Durable: "reader", AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("make the reader's consumer: %v", err)
	}
	conn := connect()
	pulls, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + notificationStream + ".reader")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	read, quick := make(chan uint64, 2), quickHeartbeat(reader)
	reading, err := consumeOwn(quick, namesOf(quick, &fixedNaming{js: r.js, stream: r.stream}), r.spec, func(message jetstream.Msg, metadata *jetstream.MsgMetadata) {
		if err := message.DoubleAck(testwait.Context(t)); err != nil {
			t.Errorf("confirm message %d: %v", metadata.Sequence.Stream, err)
		}
		read <- metadata.Sequence.Stream
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	t.Cleanup(reading.Stop)
	requireReading := func(what string, holds func() bool) {
		t.Helper()
		ended := false
		testwait.Eventually(t, what+", or the reader's end", func() bool {
			select {
			case <-reading.closed:
				ended = true
			default:
			}
			return ended || holds()
		})
		if ended {
			t.Fatalf("the reader ended before %s, although its consumer is there: %v", what, reading.err)
		}
	}
	pull, err := pulls.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for the reader's pull: %v", err)
	}
	r.store(t, intakeReader, 1, nil)
	requireReading("the message before the restart", func() bool { return len(read) == 1 })
	if got := <-read; got != 1 {
		t.Fatalf("the reader read message %d before the restart, want 1", got)
	}

	server.Stop(t)
	server.Start(t)
	for _, conn := range []*nats.Conn{conn, r.js.Conn()} {
		testwait.Eventually(t, "the connection to be back after the restart", conn.IsConnected)
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush after the restart: %v", err)
		}
	}
	r.store(t, intakeReader, 2, nil)
	requireReading("the message after the restart", func() bool { return len(read) == 1 })
	if got := <-read; got != 2 {
		t.Fatalf("the reader read message %d after the restart, want 2", got)
	}
	for before := pull.Reply; pull.Reply == before; {
		if pull, err = pulls.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("wait for the reader's pull after the restart: %v", err)
		}
	}
	questions, err := conn.SubscribeSync("$JS.API.CONSUMER.INFO." + notificationStream + ".reader")
	if err != nil {
		t.Fatal(err)
	}
	requireReading("the client's question for the consumer that nobody serves", func() bool {
		for range 2 {
			if err := conn.PublishMsg(&nats.Msg{Subject: pull.Reply, Header: nats.Header{"Status": {"503"}}}); err != nil {
				t.Fatal(err)
			}
		}
		asked, _, err := questions.Pending()
		if err != nil {
			t.Fatal(err)
		}
		return asked > 0
	})
	r.store(t, intakeReader, 3, nil)
	requireReading("the message after the client's question", func() bool { return len(read) == 1 })
	if got := <-read; got != 3 {
		t.Fatalf("the reader read message %d after the client's question, want 3", got)
	}
}

type settledStop struct {
	jetstream.Consumer
	conn *nats.Conn
}

func (c settledStop) Consume(handler jetstream.MessageHandler, options ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	consuming, err := c.Consumer.Consume(handler, options...)
	return settledStopContext{consuming, c.conn}, err
}

type settledStopContext struct {
	jetstream.ConsumeContext
	conn *nats.Conn
}

func (c settledStopContext) Stop() {
	before := c.conn.NumSubscriptions()
	c.ConsumeContext.Stop()
	for c.conn.NumSubscriptions() == before {
		time.Sleep(time.Millisecond)
	}
}

func TestAStoppedReaderWaitsForItsLastHandler(t *testing.T) {
	t.Parallel()
	r := newOwnDeliveriesRig(t, consumernames.ModeFixed)
	reader, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{Durable: "reader", AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("make the reader's consumer: %v", err)
	}
	r.store(t, intakeReader, 1, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	reading, err := consumeOwn(settledStop{reader, r.js.Conn()}, &fixedNaming{js: r.js, stream: r.stream}, r.spec, func(jetstream.Msg, *jetstream.MsgMetadata) {
		close(entered)
		<-release
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	testwait.Receive(t, "the reader's handler to begin", entered)
	reading.Stop()
	early := testwait.Holds(testwait.Bounded(t, 300*time.Millisecond, time.Second), testwait.Poll, func() bool {
		select {
		case <-reading.closed:
			return true
		default:
			return false
		}
	})
	close(release)
	if early {
		t.Fatal("the stopped reader ended while its handler still ran")
	}
	testwait.Receive(t, "the stopped reader to end after its handler", reading.closed)
}

func TestAReaderOfAClosedGenerationOpensNoConnection(t *testing.T) {
	t.Parallel()
	r := newOwnDeliveriesRig(t, consumernames.ModeFresh)
	var dialled atomic.Int64
	connect := r.spec.Connect
	r.spec.Connect = func(ctx context.Context, name string) (*nats.Conn, error) {
		dialled.Add(1)
		return connect(ctx, name)
	}
	consumers := openLagConsumers(t, r.js, r.pool, r.spec)
	physical := laneNamed(t, consumers, dispatchConsumerName(r.spec.Project)).consumer.CachedInfo().Name
	if _, err := consumers.names.again(testwait.Context(t), physical); err != nil {
		t.Fatalf("look %s up on its open connection: %v", physical, err)
	}
	consumers.Close()
	before := dialled.Load()
	if _, err := consumers.names.again(testwait.Context(t), physical); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("look %s up after its connection was closed: %v, want %v", physical, err, nats.ErrConnectionClosed)
	}
	if after := dialled.Load(); before == 0 || after != before {
		t.Fatalf("the reader opened %d connections before the close and %d after it, want some and none", before, after-before)
	}
}

type stoppedInLookup struct {
	consumerNaming
	entered, stopped chan struct{}
	after            func(context.Context) context.Context
}

func (n stoppedInLookup) again(ctx context.Context, physical string) (jetstream.Consumer, error) {
	select {
	case n.entered <- struct{}{}:
	default:
	}
	<-n.stopped
	return n.consumerNaming.again(n.after(ctx), physical)
}

func TestAReaderStoppedWhileItLooksItsConsumerUpPullsNoMore(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]func(context.Context) context.Context{
		"when the lookup still gets its answer": context.WithoutCancel,
		"when the stop ends the lookup":         func(ctx context.Context) context.Context { return ctx },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOwnDeliveriesRig(t, consumernames.ModeFixed)
			reader, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{Durable: "reader", AckPolicy: jetstream.AckExplicitPolicy})
			if err != nil {
				t.Fatalf("make the reader's consumer: %v", err)
			}
			conn := r.js.Conn()
			pulls, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + notificationStream + ".reader")
			if err != nil {
				t.Fatal(err)
			}
			seen := func() int {
				t.Helper()
				if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatal(err)
				}
				sent, _, err := pulls.Pending()
				if err != nil {
					t.Fatal(err)
				}
				return sent
			}
			r.store(t, intakeReader, 1, nats.Header{"Nats-Pin-Id": {"x"}})
			names := stoppedInLookup{consumerNaming: &fixedNaming{js: r.js, stream: r.stream}, entered: make(chan struct{}, 1), stopped: make(chan struct{}), after: after}
			reading, err := consumeOwn(reader, names, r.spec, func(message jetstream.Msg, _ *jetstream.MsgMetadata) { _ = message.Ack() })
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			testwait.Receive(t, "the reader to look its consumer up", names.entered)
			before := seen()
			reading.Stop()
			close(names.stopped)
			testwait.Receive(t, "the stopped reader to end", reading.closed)
			if after := seen(); after != before {
				t.Fatalf("the reader sent %d pulls after it was stopped, want none", after-before)
			}
		})
	}
}

type answersToLookups struct {
	consumerNaming
	left []error
}

func (n *answersToLookups) again(context.Context, string) (jetstream.Consumer, error) {
	next := n.left[0]
	n.left = n.left[1:]
	return nil, next
}

func TestALookupWithNoAnswerIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]error{
		"until the server answers":       jetstream.ErrConsumerNotFound,
		"until its stream is gone":       jetstream.ErrStreamNotFound,
		"until its connection is closed": nats.ErrConnectionClosed,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			names := &answersToLookups{left: []error{nats.ErrTimeout, nats.ErrNoResponders, last}}
			if _, err := lookUpAgain(testwait.Context(t), names, "reader", slog.New(slog.DiscardHandler)); !errors.Is(err, last) || len(names.left) != 0 {
				t.Fatalf("a lookup that got no answer twice ended with %v, %d answers unread; want %v", err, len(names.left), last)
			}
		})
	}
}
