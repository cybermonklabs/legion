//go:build natslive

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readerRoute holds a real consumer's request route unavailable by mapping that subject to one
// with no interest. The server itself answers 503; removing the mapping exposes the same consumer,
// with its messages and delivery sequence intact. No subscription stands in for a JetStream API.
type readerRoute struct {
	server  *testnats.Server
	proxy   *testnats.Proxy
	js      jetstream.JetStream
	reader  *Reader
	clock   *clocktest.Fake
	request string
}

const readerRouteStream = "READER_ROUTE"
const readerRouteSubject = "mailbox.ses_a.ctx_1"

func newReaderRoute(t *testing.T, operation string) *readerRoute {
	t.Helper()
	route := "$JS.API.CONSUMER." + operation + "." + readerRouteStream + ".*"
	server, uri := testnats.StartConfig(t, fmt.Sprintf("jetstream {}\nmappings { %q: reader.unavailable }\n", route), nil, true)
	conn := testnats.Connect(t, uri)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name: readerRouteStream, Subjects: []string{"mailbox.>"}, Storage: jetstream.MemoryStorage,
	}); err != nil {
		t.Fatalf("create the reader's stream: %v", err)
	}
	fake := clocktest.New(time.Now())
	proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
	client := serverClient(t, proxy.URL(), WithClock(fake), WithRequestWait(3*pullRetryWait))
	reader, err := client.OpenReader(testwait.Context(t), readerRouteStream, "mailbox.ses_a.*", 0)
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close(testwait.Context(t)) })
	// Prove the gate is a real no-responder, rather than a slow or empty consumer. The probe
	// reaches only the unavailable subject, so it cannot take a delivery from the reader.
	subject := "$JS.API.CONSUMER." + operation + "." + readerRouteStream + "." + reader.name
	if _, err := conn.RequestWithContext(testwait.Context(t), subject, []byte(`{"batch":1,"no_wait":true}`)); !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("the unavailable route answered %v, want nats.ErrNoResponders", err)
	}
	return &readerRoute{server: server, proxy: proxy, js: js, reader: reader, clock: fake, request: subject}
}

func (r *readerRoute) restore(t *testing.T) {
	t.Helper()
	// Keep the global account in the reload: omitting mappings leaves its old mappings in place.
	if err := r.server.Reload(t, "jetstream {}\nmappings {}\n"); err != nil {
		t.Fatalf("restore the consumer's request route: %v", err)
	}
}

// pending waits for the consumer's signal goroutine to count stored messages before a no_wait
// pull is judged. A publish acknowledgement alone precedes that signal.
func (r *readerRoute) pending(t *testing.T, want uint64) {
	t.Helper()
	testwait.Until(t, "the reader's consumer to count its stored copies", func() (uint64, bool) {
		info, err := r.reader.consumer.Info(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the consumer's pending count: %v", err)
		}
		return info.NumPending, info.NumPending == want
	})
}

type readerAnswer struct {
	messages []SubjectMessage
	pending  uint64
	err      error
}

func readerNext(ctx context.Context, reader *Reader, max int) <-chan readerAnswer {
	answered := make(chan readerAnswer, 1)
	go func() {
		messages, pending, err := reader.Next(ctx, max)
		answered <- readerAnswer{messages, pending, err}
	}()
	return answered
}

// retrying waits for the paced retry itself, not a wall-clock delay. An immediate error or an
// empty-success answer fails here, so the negative control ends for the missing retry, not a guard.
func (r *readerRoute) retrying(t *testing.T, answered <-chan readerAnswer) {
	t.Helper()
	at := r.clock.Now().Add(pullRetryWait)
	testwait.Until(t, "the reader to pace its no-responder retry", func() ([]time.Time, bool) {
		select {
		case got := <-answered:
			t.Fatalf("Next answered %v, %d, %v before its unavailable route recovered", sequencesOf(got.messages), got.pending, got.err)
		default:
		}
		armed := r.clock.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
	if sent := r.proxy.TakeSubjects(t); !slices.Contains(sent, r.request) {
		t.Fatalf("the reader sent %v, want the unavailable request %s on the wire", sent, r.request)
	}
	t.Logf("request=%s consumer=%s created=%s server=%s mapped_to=reader.unavailable (no interest); server probe=nats.ErrNoResponders, reader waiting until %s, delivered=%d next=%d",
		r.request, r.reader.name, r.reader.consumer.CachedInfo().Created.Format(time.RFC3339Nano),
		r.server.URL(), at.Format(time.RFC3339Nano), r.reader.delivered, r.reader.next)
}

// The first pull can reach a fresh consumer before its request route is available. It waits,
// paced, for that same route and then returns all ordered copies, including a short final batch.
func TestReaderWaitsForItsPullRouteWithoutSkippingCopies(t *testing.T) {
	t.Parallel()
	r := newReaderRoute(t, "MSG.NEXT")
	var want []uint64
	for index := range 5 {
		storeMessage(t, r.js, "mailbox.ses_b.ctx_1", nil, "another reader's")
		want = append(want, storeMessage(t, r.js, readerRouteSubject, nats.Header{"Envoy-Index": {fmt.Sprint(index)}}, fmt.Sprint(index)))
	}
	r.pending(t, 5)
	name := r.reader.name
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	answered := readerNext(ctx, r.reader, 2)
	r.retrying(t, answered)
	r.clock.Advance(pullRetryWait)
	r.retrying(t, answered)
	r.restore(t)
	r.clock.Advance(pullRetryWait)
	first := testwait.Receive(t, "the first ordered copies after the route recovered", answered)
	if first.err != nil || first.pending != 3 || !slices.Equal(sequencesOf(first.messages), want[:2]) {
		t.Fatalf("Next after the route recovered = %v, %d, %v; want %v with three pending", sequencesOf(first.messages), first.pending, first.err, want[:2])
	}
	rest, _ := readAll(t, r.reader, 4)
	all := append(first.messages, rest...)
	if got := sequencesOf(all); !slices.Equal(got, want) {
		t.Fatalf("the reader returned %v, want every copy %v in order", got, want)
	}
	for index, message := range all {
		if message.Subject != readerRouteSubject || string(message.Data) != fmt.Sprint(index) ||
			!slices.Equal(message.Header["Envoy-Index"], []string{fmt.Sprint(index)}) || message.Time.IsZero() {
			t.Errorf("copy %d = %+v, want its stored subject, body, header and time", index, message)
		}
	}
	if r.reader.name != name || r.reader.delivered != 5 || r.reader.next != want[4]+1 {
		t.Errorf("the retry left consumer %s, delivered %d, next %d; want the same consumer %s, delivered 5, next %d", r.reader.name, r.reader.delivered, r.reader.next, name, want[4]+1)
	}
	if messages, pending, err := r.reader.Next(ctx, 4); err != nil || len(messages) != 0 || pending != 0 {
		t.Errorf("Next at the tail = %v, %d, %v; want empty, exhausted, nil", sequencesOf(messages), pending, err)
	}
}

// An empty fetch whose pending-count request has no responder is not exhaustion. Only Info is
// retried: copies stored while it waits stay unread for the next call, with the cursor unchanged.
func TestReaderRetriesOnlyThePendingCountAfterAnEmptyPull(t *testing.T) {
	t.Parallel()
	r := newReaderRoute(t, "INFO")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	answered := readerNext(ctx, r.reader, 4)
	r.retrying(t, answered)
	want := []uint64{
		storeMessage(t, r.js, readerRouteSubject, nil, "first"),
		storeMessage(t, r.js, readerRouteSubject, nil, "second"),
	}
	r.restore(t)
	r.pending(t, 2)
	r.clock.Advance(pullRetryWait)
	got := testwait.Receive(t, "the pending count once its route recovered", answered)
	if got.err != nil || len(got.messages) != 0 || got.pending != 2 || r.reader.delivered != 0 || r.reader.next != 0 {
		t.Fatalf("Next = %v, %d, %v with delivered %d, next %d; want no messages, two pending and an unchanged cursor", sequencesOf(got.messages), got.pending, got.err, r.reader.delivered, r.reader.next)
	}
	messages, _ := readAll(t, r.reader, 4)
	if got := sequencesOf(messages); !slices.Equal(got, want) {
		t.Errorf("the next call read %v, want the copies %v the Info retry did not consume", got, want)
	}
}

// A route that never becomes available stays an error, and both the caller and the default
// request wait bound it. Cancelling a paced retry needs no clock move or restored route.
func TestReaderUnavailableRoutesKeepCancellationAndDeadlines(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"MSG.NEXT", "INFO"} {
		for _, end := range []string{"cancel", "deadline", "request wait"} {
			t.Run(operation+"/"+end, func(t *testing.T) {
				t.Parallel()
				r := newReaderRoute(t, operation)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				if end == "deadline" {
					var endDeadline context.CancelFunc
					ctx, endDeadline = clock.WithShownTimeout(r.clock, ctx, 2*pullRetryWait)
					defer endDeadline()
				} else if end == "request wait" {
					ctx = context.Background()
				}
				answered := readerNext(ctx, r.reader, 4)
				r.retrying(t, answered)
				want := context.DeadlineExceeded
				if end == "cancel" {
					want = context.Canceled
					cancel()
				} else {
					r.clock.Advance(3 * pullRetryWait)
				}
				got := testwait.Receive(t, "the unavailable read to end at its bound", answered)
				if !errors.Is(got.err, want) || len(got.messages) != 0 || got.pending != 0 || r.reader.delivered != 0 || r.reader.next != 0 {
					t.Errorf("Next = %v, %d, %v with delivered %d, next %d; want %v without cursor progress", sequencesOf(got.messages), got.pending, got.err, r.reader.delivered, r.reader.next, want)
				}
			})
		}
	}
}

// A real consumer's batch-size refusal is not a route gap and is never retried or reported as
// empty. A retry would arm the fake clock instead of returning that refusal.
func TestReaderDoesNotRetryAConsumerRefusal(t *testing.T) {
	t.Parallel()
	r := newReaderRoute(t, "MSG.NEXT")
	r.restore(t)
	config := r.reader.consumer.CachedInfo().Config
	config.MaxRequestBatch = 1
	if _, err := r.js.UpdateConsumer(testwait.Context(t), readerRouteStream, config); err != nil {
		t.Fatalf("set the consumer's maximum batch size: %v", err)
	}
	answered := readerNext(testwait.Context(t), r.reader, 2)
	var got readerAnswer
	testwait.Until(t, "the reader to return the consumer's refusal without retry", func() ([]time.Time, bool) {
		select {
		case got = <-answered:
			return nil, true
		default:
		}
		armed := r.clock.Armed()
		if slices.ContainsFunc(armed, r.clock.Now().Add(pullRetryWait).Equal) {
			t.Fatal("the consumer's batch-size refusal was retried as a route gap")
		}
		return armed, false
	})
	if got.err == nil || errors.Is(got.err, nats.ErrNoResponders) || len(got.messages) != 0 || got.pending != 0 {
		t.Errorf("Next = %v, %d, %v; want the consumer's non-no-responder refusal", sequencesOf(got.messages), got.pending, got.err)
	}
}

// readerBatchFailure adds a terminal error to a batch delivered by the real server. It exercises
// the retry boundary after delivery, without substituting messages or answering any NATS request.
type readerBatchFailure struct {
	jetstream.MessageBatch
}

func (b readerBatchFailure) Error() error {
	if err := b.MessageBatch.Error(); err != nil {
		return err
	}
	return nats.ErrNoResponders
}

type readerPartialFailure struct {
	jetstream.Consumer
	pulls int
}

func (c *readerPartialFailure) FetchNoWait(max int) (jetstream.MessageBatch, error) {
	c.pulls++
	batch, err := c.Consumer.FetchNoWait(max)
	if err != nil {
		return nil, err
	}
	return readerBatchFailure{batch}, nil
}

// A terminal no-responder after deliveries is not an unanswered read. Keep the partial batch and
// its error distinct, and do not pull again after its advanced cursor, dropping those copies.
func TestReaderDoesNotRetryPastAPartialBatch(t *testing.T) {
	t.Parallel()
	r := newReaderRoute(t, "MSG.NEXT")
	r.restore(t)
	var want []uint64
	for range 4 {
		want = append(want, storeMessage(t, r.js, readerRouteSubject, nil, "copy"))
	}
	r.pending(t, 4)
	consumer := r.reader.consumer
	failed := &readerPartialFailure{Consumer: consumer}
	r.reader.consumer = failed
	type pullAnswer struct {
		readerAnswer
		lost bool
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	answered := make(chan pullAnswer, 1)
	go func() {
		messages, pending, lost, err := r.reader.pull(ctx, 2)
		answered <- pullAnswer{readerAnswer{messages, pending, err}, lost}
	}()
	var got pullAnswer
	testwait.Until(t, "the failed partial batch to return without a second pull", func() ([]time.Time, bool) {
		select {
		case got = <-answered:
			return nil, true
		default:
		}
		armed := r.clock.Armed()
		if slices.ContainsFunc(armed, r.clock.Now().Add(pullRetryWait).Equal) {
			t.Fatal("the failed partial batch was discarded for a retry past its cursor")
		}
		return armed, false
	})
	r.reader.consumer = consumer
	messages, pending, lost, err := got.messages, got.pending, got.lost, got.err
	if !errors.Is(err, nats.ErrNoResponders) || lost || pending != 2 ||
		!slices.Equal(sequencesOf(messages), want[:2]) || failed.pulls != 1 ||
		r.reader.delivered != 2 || r.reader.next != want[1]+1 {
		t.Fatalf("pull = %v, %d, lost %t, %v after %d pulls, delivered %d, next %d; want the first two copies and their error after one pull",
			sequencesOf(messages), pending, lost, err, failed.pulls, r.reader.delivered, r.reader.next)
	}
	rest, _ := readAll(t, r.reader, 4)
	if got := sequencesOf(append(messages, rest...)); !slices.Equal(got, want) {
		t.Errorf("the partial batch and subsequent read returned %v, want every copy %v in order", got, want)
	}
}

// A Next whose pull fails after its consumer delivered messages ends the reader. That call answers
// none of the messages its pull took, and the reader's cursor is past them, so every later Next
// answers that failure and reads nothing: no call answers the copies after the ones the failed
// call took, which would skip those.
func TestAReaderEndsAtANextThatFailedAfterItsConsumerDelivered(t *testing.T) {
	t.Parallel()
	r := newReaderRoute(t, "MSG.NEXT")
	r.restore(t)
	var want []uint64
	for range 4 {
		want = append(want, storeMessage(t, r.js, readerRouteSubject, nil, "copy"))
	}
	r.pending(t, 4)
	consumer := r.reader.consumer
	r.reader.consumer = &readerPartialFailure{Consumer: consumer}
	messages, _, err := r.reader.Next(testwait.Context(t), 2)
	r.reader.consumer = consumer
	if !errors.Is(err, nats.ErrNoResponders) || len(messages) != 0 {
		t.Fatalf("the Next whose pull failed after two deliveries = %v, %v; want no message and the pull's error", sequencesOf(messages), err)
	}
	for range 2 {
		later, pending, err := r.reader.Next(testwait.Context(t), 4)
		if !errors.Is(err, nats.ErrNoResponders) || len(later) != 0 || pending != 0 {
			t.Fatalf("a Next after the failed one = %v, %d, %v; want no message and the earlier failure, not the copies after %v, which the failed call took", sequencesOf(later), pending, err, want[:2])
		}
	}
}
