package intake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const heldBacklog = 3

type heldOnce struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}

	mu    sync.Mutex
	from  time.Time
	until time.Time
}

func newHeldOnce() *heldOnce {
	return &heldOnce{entered: make(chan struct{}), release: make(chan struct{})}
}

func (h *heldOnce) hold(ctx context.Context) {
	first := false
	h.once.Do(func() {
		first = true
		h.mu.Lock()
		h.from = time.Now()
		h.mu.Unlock()
		close(h.entered)
	})
	if !first {
		return
	}
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

func (h *heldOnce) releaseAfter(t *testing.T, wait time.Duration) {
	t.Helper()
	testwait.Receive(t, "the first delivery to reach the hold", h.entered)
	timer := time.AfterFunc(wait, func() {
		h.mu.Lock()
		h.until = time.Now()
		h.mu.Unlock()
		close(h.release)
	})
	t.Cleanup(func() { timer.Stop() })
}

func (h *heldOnce) window() (from, until time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.from, h.until
}

func publishHeldBacklog(t *testing.T, js jetstream.JetStream, feed *dispatchFeed) {
	t.Helper()
	for i := range heldBacklog {
		publishIssueEvent(t, js, feed, fmt.Sprintf("CAPTURE-%d", 300+i), i+1)
	}
}

func publishIssueEvent(t *testing.T, js jetstream.JetStream, feed *dispatchFeed, key string, id int) {
	t.Helper()
	publish(t, js, "notifications.dispatch.issue."+key+".issue.updated", feed.published(t,
		fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":1,"notify":true,"type":"issue.updated","actor":{"kind":"user","id":"someone"},`+
			`"payload":{"key":%q,"status":"backlog","title":"a held event","parent":null,"rank":"A","labels":[],"resolved_repo":"sjawhar/legion"}}`, id, key, key)))
}

func issueConsumer(t *testing.T, stream jetstream.Stream, durable string, ackWait time.Duration) jetstream.Consumer {
	t.Helper()
	consumer, err := stream.CreateOrUpdateConsumer(testwait.Context(t), jetstream.ConsumerConfig{
		Durable:       durable,
		FilterSubject: "notifications.dispatch.issue.>",
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       ackWait,
	})
	if err != nil {
		t.Fatalf("create the %s consumer: %v", durable, err)
	}
	return consumer
}

//nolint:paralleltest // its counts hold only while the keeper's ticks, a third of its 2 s window apart, land inside that window: a margin the load of tests beside it can eat.
func TestAFactHeldPastItsAcknowledgementWindowIsDeliveredOnceAndPreparedOnce(t *testing.T) {
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	progress := watchProgressSignals(t, js)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read
	spec.AckWait = 2 * time.Second
	spec.HandlerLimit = time.Minute
	var mu sync.Mutex
	prepared := map[string]int{}
	spec.PrepareRepository = func(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
		mu.Lock()
		defer mu.Unlock()
		prepared[issue.Key]++
		return issue, nil
	}
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	publishHeldBacklog(t, js, feed)

	held := newHeldOnce()
	defer runConsumers(t, consumers, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		held.hold(ctx)
		return Result{}, nil
	}))()
	held.releaseAfter(t, 3*spec.AckWait)

	testwait.Eventually(t, "every event of the held backlog prepared", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(prepared) == heldBacklog
	})
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))

	from, until := held.window()
	if until.IsZero() {
		t.Fatalf("the row's hold was never freed, so it has no window to count the daemon's progress signals in")
	}
	if signals := progress(from.Add(spec.AckWait), until); signals < 1 {
		t.Errorf("the daemon made no progress signal for the held fact between %s after it was held and its release %s later, want at least one: nothing reported it in progress past its acknowledgement window",
			spec.AckWait, until.Sub(from))
	}

	const heldFactLine = "an intake fact outlived its acknowledgement window and was held in progress while it ran"
	written := logs.String()
	const heldEvent = "dispatch-1"
	var heldLine string
	count := 0
	for line := range strings.SplitSeq(written, "\n") {
		if strings.Contains(line, heldFactLine) && logValue(line, "event_id") == heldEvent {
			count++
			heldLine = line
		}
	}
	if count != 1 {
		t.Fatalf("the consumer logged %d long handlings of %s, want one:\n%s", count, heldEvent, written)
	}
	for key, want := range map[string]string{"consumer": dispatchConsumerName(spec.Project), "delivered": "1"} {
		if got := logValue(heldLine, key); got != want {
			t.Errorf("the held fact's %s = %q, want %q: %s", key, got, want, heldLine)
		}
	}
	if logValue(heldLine, "took") == "" {
		t.Errorf("the held fact's line names no took: %s", heldLine)
	}

	mu.Lock()
	defer mu.Unlock()
	for key, count := range prepared {
		if count != 1 {
			t.Errorf("%s prepared %d times, want once: its event was delivered again while the daemon was still working on the backlog", key, count)
		}
	}
	read := testwait.Context(t)
	item, err := stream.Consumer(read, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatalf("read the Dispatch consumer: %v", err)
	}
	info, err := item.Info(read)
	if err != nil {
		t.Fatalf("read the Dispatch consumer's info: %v", err)
	}
	if info.Delivered.Consumer != heldBacklog {
		t.Errorf("JetStream delivered %d messages for a backlog of %d, want one delivery each: the held fact was not reported in progress",
			info.Delivered.Consumer, heldBacklog)
	}
}

func TestAFactHeldPastItsAcknowledgementWindowIsDeliveredTwiceWithNoProgressSignal(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	const ackWait = 2 * time.Second
	publishHeldBacklog(t, js, newDispatchFeed())

	consumer := issueConsumer(t, stream, "held-control", ackWait)

	held := newHeldOnce()
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	entered := map[uint64]int{}
	var first uint64
	consuming, err := consumer.Consume(func(message jetstream.Msg) {
		metadata, err := message.Metadata()
		if err != nil {
			t.Errorf("read a control message's metadata: %v", err)
			return
		}
		mu.Lock()
		if first == 0 {
			first = metadata.Sequence.Stream
		}
		entered[metadata.Sequence.Stream]++
		mu.Unlock()
		held.hold(ctx)
		if err := message.Ack(); err != nil {
			t.Errorf("acknowledge a control message: %v", err)
		}
	}, jetstream.PullMaxMessages(heldBacklog+1))
	if err != nil {
		t.Fatalf("consume the control consumer: %v", err)
	}
	defer func() {
		consuming.Stop()
		testwait.Receive(t, "the control consumer to close", consuming.Closed())
	}()
	defer cancel()
	held.releaseAfter(t, 3*ackWait)

	testwait.Eventually(t, "the control's first message delivered again and the rest of its backlog delivered", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return entered[first] >= 2 && len(entered) == heldBacklog
	})

	info, err := consumer.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the control consumer's info: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if entered[first] < 2 {
		t.Errorf("the control's handler was entered %d times with stream sequence %d, want at least twice: a message held past its window with no progress signal is delivered again",
			entered[first], first)
	}
	if info.Delivered.Consumer <= heldBacklog {
		t.Errorf("JetStream delivered %d messages for a backlog of %d with no progress signal, want more than the backlog: nothing held the redelivery off",
			info.Delivered.Consumer, heldBacklog)
	}
}

const progressEvery = 20 * time.Millisecond

type countedProgress struct {
	jetstream.Msg
	mu      sync.Mutex
	signals int
	blocks  chan struct{}
}

func (c *countedProgress) InProgress() error {
	c.mu.Lock()
	c.signals++
	c.mu.Unlock()
	<-c.blocks
	return c.Msg.InProgress()
}

func (c *countedProgress) reported() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.signals
}

func TestTheProgressSignalStopsWhenItsHandlerEnds(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	publishIssueEvent(t, js, newDispatchFeed(), "CAPTURE-310", 1)
	consumer := issueConsumer(t, stream, "progress-stop", time.Minute)
	message, err := consumer.Next()
	if err != nil {
		t.Fatalf("fetch the row's message: %v", err)
	}

	synctest.Test(t, func(t *testing.T) {
		counted := &countedProgress{Msg: message, blocks: make(chan struct{})}
		stop := keepInProgress(context.Background(), counted, progressEvery, slog.New(slog.NewTextHandler(&lockedBuffer{}, nil)))
		free := sync.OnceFunc(func() { close(counted.blocks) })
		defer stop()
		defer free()
		time.Sleep(progressEvery)
		synctest.Wait()
		if counted.reported() == 0 {
			t.Fatalf("the keeper has not reported the message in progress one interval after it started")
		}

		returned := make(chan struct{})
		go func() {
			stop()
			close(returned)
		}()
		select {
		case <-returned:
			t.Fatalf("stop() returned while a progress signal was still in flight, want it to wait for it: it returns only once the keeper's goroutine has ended, which is what lets its caller nak the message after it")
		case <-time.After(3 * progressEvery):
		}

		free()
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Fatalf("stop() did not return once the signal it was waiting on was freed")
		}

		stopped := counted.reported()
		time.Sleep(3 * progressEvery)
		synctest.Wait()
		if after := counted.reported(); after != stopped {
			t.Errorf("the keeper reported the message in progress %d more times after stop() returned, want none: stop returns only once its goroutine has ended, so no tick can still be in flight",
				after-stopped)
		}
	})
}

const progressSignal = "+WPI"

func watchProgressSignals(t *testing.T, js jetstream.JetStream) func(from, until time.Time) int {
	t.Helper()
	var mu sync.Mutex
	var made []time.Time
	subscription, err := js.Conn().Subscribe("$JS.ACK.>", func(signal *nats.Msg) {
		if string(signal.Data) != progressSignal {
			return
		}
		mu.Lock()
		made = append(made, time.Now())
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("watch the acknowledgement subject: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	return func(from, until time.Time) int {
		mu.Lock()
		defer mu.Unlock()
		count := 0
		for _, at := range made {
			if !at.Before(from) && !at.After(until) {
				count++
			}
		}
		return count
	}
}

const nakFailure = "retryable intake processing failure"

type heldNak struct {
	buffer lockedBuffer
	hold   time.Duration

	mu    sync.Mutex
	naks  int
	first time.Time
	from  time.Time
	until time.Time
}

const holdsNak = 2

func (h *heldNak) Write(p []byte) (int, error) {
	written, err := h.buffer.Write(p)
	if !bytes.Contains(p, []byte(nakFailure)) {
		return written, err
	}
	h.mu.Lock()
	h.naks++
	if h.naks == 1 {
		h.first = time.Now()
	}
	holding := h.naks == holdsNak
	if holding {
		h.from = time.Now()
	}
	h.mu.Unlock()
	if !holding {
		return written, err
	}
	time.Sleep(h.hold)
	h.mu.Lock()
	h.until = time.Now()
	h.mu.Unlock()
	return written, err
}

func (h *heldNak) window() (first, from, until time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.first, h.from, h.until
}

//nolint:paralleltest // it bounds the retry at a quarter of its 2 s window, 500 ms, a wall-clock bound the load of tests beside it can cross.
func TestTheProgressSignalStopsBeforeTheNakThatKeepsItsDelay(t *testing.T) {
	pool := migratedPool(t)
	seedOwnedIntakeIssue(t, pool, "CAPTURE-320")
	js, stream := testJetStream(t)
	progress := watchProgressSignals(t, js)

	spec := consumerSpec(&lockedBuffer{})
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read
	spec.AckWait, spec.NakDelay = 2*time.Second, 50*time.Millisecond
	spec.HandlerLimit = time.Minute
	held := &heldNak{hold: spec.AckWait/3 + 100*time.Millisecond}
	spec.Logger = slog.New(slog.NewTextHandler(held, nil))
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	publishIssueEvent(t, js, feed, "CAPTURE-320", 1)

	var mu sync.Mutex
	var entered []time.Time
	defer runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		mu.Lock()
		entered = append(entered, time.Now())
		delivery := len(entered)
		mu.Unlock()
		if delivery <= holdsNak {
			return Result{}, errors.New("a fact this row's handler refuses, so consumeMessage naks its message")
		}
		return Result{}, nil
	}))()

	testwait.Eventually(t, "the refused fact retried twice and then applied", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(entered) > holdsNak
	})
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))

	// The warning is written immediately before sending the NAK, after the
	// failure transaction has completed. The handler's entry includes that
	// transaction and does not measure how the broker honored the NAK.
	firstNak, from, until := held.window()
	if firstNak.IsZero() {
		t.Fatal("the row has no first NAK")
	}
	mu.Lock()
	retry := entered[1].Sub(firstNak)
	mu.Unlock()
	if retry < 0 || retry > spec.AckWait/4 {
		t.Errorf("the naked fact was delivered again after %s, want nearer its %s nak delay than its %s acknowledgement window: a progress signal after the nak reset the server's redelivery timer",
			retry, spec.NakDelay, spec.AckWait)
	}
	if from.IsZero() || until.IsZero() {
		t.Fatalf("the row held no nak line, so nothing widened the window a keeper that outlived its handler would tick in")
	}
	if signals := progress(from, until); signals != 0 {
		t.Errorf("the daemon reported the message in progress %d times between its handler's end and its nak, want none: the keeper has to stop before the terminal call, not in a defer after it",
			signals)
	}
}

//nolint:paralleltest // it bounds the cut at twice its 600 ms limit, a wall-clock bound the load of tests beside it can cross.
func TestTheProgressSignalsHandlerIsCutAtItsLimit(t *testing.T) {
	pool := migratedPool(t)
	seedOwnedIntakeIssue(t, pool, "CAPTURE-330")
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read
	spec.HandlerLimit = 600 * time.Millisecond
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	beforePublish := time.Now()
	publishIssueEvent(t, js, feed, "CAPTURE-330", 1)

	held := newHeldOnce()
	var mu sync.Mutex
	var entered []time.Time
	var cutAt time.Time
	var cutBy error
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		mu.Lock()
		entered = append(entered, time.Now())
		first := len(entered) == 1
		mu.Unlock()
		held.hold(ctx)
		if first {
			mu.Lock()
			cutAt, cutBy = time.Now(), ctx.Err()
			mu.Unlock()
		}
		return Result{}, nil
	}))
	defer stop()

	testwait.Eventually(t, "the cut fact delivered again", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(entered) >= 2
	})
	stop()

	mu.Lock()
	cut, sincePublish, again, by := cutAt.Sub(entered[0]), cutAt.Sub(beforePublish), entered[1].Sub(cutAt), cutBy
	mu.Unlock()
	if !errors.Is(by, context.DeadlineExceeded) || cut > 2*spec.HandlerLimit {
		t.Errorf("the handler that never ends was cut %s after its first delivery began, by %v, want its %s handler limit's deadline within that limit: the limit is the only thing that ends this handling",
			cut, by, spec.HandlerLimit)
	}
	if sincePublish < spec.HandlerLimit {
		t.Errorf("the handler that never ends was cut %s after its message's publish began, want no sooner than its %s handler limit, which starts only once the message is delivered",
			sincePublish, spec.HandlerLimit)
	}
	if again < 0 {
		t.Errorf("the cut fact was delivered again %s before its handling was cut, want no sooner than that cut", -again)
	}
	line := logLine(logs.String(), "an intake handler outran its limit and was cut")
	if line == "" {
		t.Fatalf("no line says an intake handler outran its limit and was cut, in:\n%s", logs.String())
	}
	for _, attribute := range []string{"consumer=", "event_id=", "fact=intake.DispatchIssue", "limit=" + spec.HandlerLimit.String()} {
		if !strings.Contains(line, attribute) {
			t.Errorf("the cut handler's line carries no %s, which is what names the cut: %s", attribute, line)
		}
	}
}
