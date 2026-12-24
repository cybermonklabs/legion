package bus_test

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requestClient(t *testing.T, options ...bus.ConnectOption) (*testnats.Server, string, *bus.Client) {
	t.Helper()
	server, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.Answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return server, url, client
}

func forwardEnvelope(name string) contracts.Envelope {
	return contracts.Envelope{
		EventID:       "evt-" + name,
		Source:        "dispatch",
		SourceEventID: "src-" + name,
		Topic:         "notifications.role.request-test",
		DedupeKey:     "envoy.role.forward.dispatch-" + name,
		IssuedAt:      contracts.NowMillis(),
	}
}

func responder(t *testing.T, url, subject, marker string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe(subject, func(message *natsgo.Msg) {
		_ = message.Respond(nil)
		_ = conn.Publish(marker, nil)
	}); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}
}

func markerOn(t *testing.T, client *bus.Client, subject string) <-chan *natsgo.Msg {
	t.Helper()
	marked := make(chan *natsgo.Msg, 1)
	sub, err := client.Connection().ChanSubscribe(subject, marked)
	if err != nil {
		t.Fatalf("subscribe the marker %s on the client's connection: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the marker's subscription: %v", err)
	}
	return marked
}

func answerOf(t *testing.T, outcome <-chan error) error {
	t.Helper()
	return testwait.Receive(t, "the answer to the window's send", outcome)
}

func requestSent(t *testing.T, what string, request func() <-chan error) <-chan error {
	t.Helper()
	var outcome <-chan error
	testwait.Returns(t, what, func() { outcome = request() })
	return outcome
}

func TestARequestIsAnsweredByTheStreamsAcknowledgementAlone(t *testing.T) {
	t.Parallel()
	requestClock := clocktest.New(time.Now())
	_, url, client := requestClient(t, bus.WithRequestClock(requestClock))
	window := client.WindowUntil(nil)

	stored := contracts.LegacyAgentSubject("ses_request_stored")
	acknowledged := requestSent(t, "the stored Request to send", func() <-chan error {
		return window.Request(stored, forwardEnvelope("stored"), bus.RequestOptions{MsgID: bus.ForwardMsgID("stored", stored), Timeout: testwait.UntilGiveUp(t)})
	})
	if err := answerOf(t, acknowledged); err != nil {
		t.Fatalf("a Request the stream acknowledged, with nobody subscribed to its subject, returned %v, want nil", err)
	}

	const uncaptured, marker = "notifications.role.request-receipt", "test.request-receipt.marker"
	marked := markerOn(t, client, marker)
	responder(t, url, uncaptured, marker)
	const receiptTimeout = 300 * time.Millisecond
	receiptDue := requestClock.Now().Add(receiptTimeout)
	outcome := requestSent(t, "the receipt's Request to send", func() <-chan error {
		return window.Request(uncaptured, forwardEnvelope("receipt"), bus.RequestOptions{MsgID: bus.ForwardMsgID("receipt", uncaptured), Timeout: receiptTimeout})
	})
	testwait.Receive(t, "the marker the responder sent behind its empty receipt", marked)
	requestClock.Set(receiptDue)
	err := answerOf(t, outcome)
	if !errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("a Request its receiver answered with an empty receipt returned %v, want ErrNotAcknowledged: the stream stored nothing of it", err)
	}
}

func TestARequestNobodyAnswersIsNotAcknowledgedWithinItsTimeout(t *testing.T) {
	t.Parallel()
	const timeout = time.Hour
	armed := make(chan time.Time, 1)
	expired := make(chan time.Time, 1)
	flushed := make(chan struct{})
	_, _, client := requestClient(t, bus.WithRequestExpiry(func(deadline time.Time) (<-chan time.Time, func()) {
		armed <- deadline
		return expired, func() { close(flushed) }
	}))
	const subject = "notifications.role.request-nobody"
	sentAfter := time.Now()
	outcome := requestSent(t, "the unanswered Request to read its connection's state and send", func() <-chan error {
		return client.WindowUntil(nil).Request(subject, forwardEnvelope("nobody"), bus.RequestOptions{MsgID: bus.ForwardMsgID("nobody", subject), Timeout: timeout})
	})
	deadline := testwait.Receive(t, "the Request to arm its timeout", armed)
	if deadline.Before(sentAfter.Add(timeout)) || deadline.After(time.Now().Add(timeout)) {
		t.Fatalf("the Request armed deadline %s, want its %s timeout after the send", deadline, timeout)
	}
	select {
	case <-flushed:
	case err := <-outcome:
		t.Fatalf("the unanswered Request ended before its flush: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the unanswered Request did not flush")
	}
	select {
	case err := <-outcome:
		t.Fatalf("the unanswered Request ended before its expiry: %v", err)
	default:
	}
	expired <- deadline
	if err := answerOf(t, outcome); !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("an unanswered Request returned %v, want ErrNotAcknowledged, not ErrUnavailable", err)
	}
}

func TestAnUnansweredRequestSaysWhetherItsPublishWasConfirmed(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	requestClock := clocktest.New(time.Now())
	server, _, client := requestClient(t, bus.WithRequestClock(requestClock), bus.WithRequestExpiry(func(time.Time) (<-chan time.Time, func()) {
		switch requests.Add(1) {
		case 1:
			expired := make(chan time.Time, 1)
			expired <- time.Now()
			return expired, nil
		case 2:
			expired := make(chan time.Time, 1)
			return expired, func() { expired <- time.Now() }
		}
		return nil, nil
	}))
	window := client.WindowUntil(nil)

	for _, name := range []string{"confirmed", "confirmed-flushed-first"} {
		subject := "notifications.role.request-" + name
		err := answerOf(t, window.Request(subject, forwardEnvelope(name),
			bus.RequestOptions{MsgID: bus.ForwardMsgID(name, subject), Timeout: time.Hour}))
		if !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrPublishUnconfirmed) {
			t.Fatalf("an unanswered Request (%s) whose publish was confirmed returned %v, want ErrNotAcknowledged and not ErrPublishUnconfirmed", name, err)
		}
	}

	thaw := server.Freeze(t)
	const unconfirmedTimeout = 500 * time.Millisecond
	unconfirmedDue := requestClock.Now().Add(unconfirmedTimeout)
	outcome := requestSent(t, "the unconfirmed Request to read its connection's state and send", func() <-chan error {
		return window.Request("notifications.role.request-unconfirmed", forwardEnvelope("unconfirmed"),
			bus.RequestOptions{MsgID: bus.ForwardMsgID("unconfirmed", "notifications.role.request-unconfirmed"), Timeout: unconfirmedTimeout})
	})
	err := bus.EndsOnlyAt(t, requestClock, unconfirmedDue, "the unconfirmed Request's own timeout", outcome)
	connected := client.Connected()
	thaw()
	if !connected {
		t.Fatal("the client lost its connection while the server was frozen; the Request says nothing about an unconfirmed flush")
	}
	if !errors.Is(err, bus.ErrPublishUnconfirmed) || !errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("an unanswered Request whose flush ran out of time returned %v, want ErrNotAcknowledged wrapping ErrPublishUnconfirmed", err)
	}
}

func TestRequestsUnderOneMsgIDLeaveTheStreamOneCopy(t *testing.T) {
	t.Parallel()
	_, _, client := requestClient(t)
	window := client.WindowUntil(nil)
	item := forwardEnvelope("once")
	holder := contracts.LegacyAgentSubject("ses_request_once")
	other := contracts.LegacyAgentSubject("ses_request_other")

	for attempt := 1; attempt <= 2; attempt++ {
		opts := bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, holder), Timeout: testwait.UntilGiveUp(t)}
		if err := answerOf(t, window.Request(holder, item, opts)); err != nil {
			t.Fatalf("attempt %d returned %v, want nil", attempt, err)
		}
	}
	opts := bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, other), Timeout: testwait.UntilGiveUp(t)}
	if err := answerOf(t, window.Request(other, item, opts)); err != nil {
		t.Fatalf("the Request to the second subject returned %v, want nil", err)
	}

	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: "notifications.agent.>"})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if got := info.State.Subjects[holder]; got != 1 {
		t.Errorf("the stream holds %d copies on %s after two Requests, want 1", got, holder)
	}
	if got := info.State.Subjects[other]; got != 1 {
		t.Errorf("the stream holds %d copies on %s, want 1", got, other)
	}
}

const requestLostAnswerWithin = 10 * time.Second

func TestARequestWhoseConnectionIsLostAnswersUnavailable(t *testing.T) {
	t.Parallel()
	lost := make(chan struct{})
	var sleepsOn atomic.Pointer[<-chan struct{}]
	server, _, client := requestClient(t,
		bus.WithBeforeRequestFlush(func() { <-lost }),
		bus.WithBeforeRequestWait(func(loss <-chan struct{}) { sleepsOn.Store(&loss) }))
	heard := make(chan struct{})
	client.AddDisconnectHook(sync.OnceFunc(func() { close(heard) }))
	release := make(chan struct{})
	endLife := sync.OnceFunc(func() { close(release) })
	t.Cleanup(endLife)
	bus.BeforeReportEndsLife(client.Connection(), func() { <-release })
	window := client.WindowUntil(nil)

	pending := window.Request("notifications.role.request-lost", forwardEnvelope("lost"), bus.RequestOptions{MsgID: bus.ForwardMsgID("lost", "notifications.role.request-lost"), Timeout: 24 * time.Hour})
	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (string, bool) {
		conn := client.Connection()
		if conn == nil {
			return "the client holds no connection", true
		}
		status := conn.Status()
		return "the client's connection is " + status.String(), status != natsgo.CONNECTED
	})
	close(lost)
	testwait.Receive(t, "the client's disconnect hooks to run", heard)
	testwait.Until(t, "the request's wait to sleep on a loss it has not seen", func() (string, bool) {
		loss := sleepsOn.Load()
		if loss == nil {
			return "the wait has not slept yet", false
		}
		select {
		case <-*loss:
			return "the wait sleeps on a loss it has seen, and wakes", false
		default:
			return "the wait sleeps on a loss it has not seen", true
		}
	})
	endLife()
	select {
	case err := <-pending:
		if !errors.Is(err, bus.ErrUnavailable) || errors.Is(err, bus.ErrNotAcknowledged) {
			t.Fatalf("a Request whose connection was lost returned %v, want ErrUnavailable", err)
		}
	case <-time.After(requestLostAnswerWithin):
		t.Fatalf("a Request whose window's life ended after the client heard of the loss gave no answer within %s, want ErrUnavailable at the life's end", requestLostAnswerWithin)
	}

	select {
	case err := <-window.Request("notifications.role.request-lost", forwardEnvelope("after"), bus.RequestOptions{MsgID: bus.ForwardMsgID("after", "notifications.role.request-lost")}):
		if !errors.Is(err, bus.ErrUnavailable) {
			t.Fatalf("a Request on a lost window answered %v, want ErrUnavailable", err)
		}
	default:
		t.Fatal("a Request on a lost window returned with no answer, as if it had sent something")
	}
}

func TestARequestToASubjectNATSRefusesIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	_, _, client := requestClient(t)
	select {
	case err := <-client.WindowUntil(nil).Request("notifications.agent..bad", forwardEnvelope("bad"), bus.RequestOptions{MsgID: bus.ForwardMsgID("bad", "notifications.agent..bad")}):
		if !errors.Is(err, bus.ErrRefused) {
			t.Fatalf("a Request to an invalid subject answered %v, want ErrRefused", err)
		}
	default:
		t.Fatal("a Request to an invalid subject returned with no answer")
	}
}

func TestARequestAFullStreamRefusesIsAnsweredByThatRefusalAtOnce(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	_, _, client := requestClient(t, bus.WithStreamMaxBytes(limit), bus.WithRequestExpiry(func(time.Time) (<-chan time.Time, func()) {
		return make(chan time.Time), nil
	}))
	bustest.FillStream(t, client)

	holder := contracts.LegacyAgentSubject("ses_request_full")
	item := forwardEnvelope("full")
	err := answerOf(t, client.WindowUntil(nil).Request(holder, item,
		bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, holder), Timeout: testwait.UntilGiveUp(t)}))
	if !errors.Is(err, bus.ErrStreamFull) || errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrRefused) {
		t.Fatalf("a Request the full stream refused = %v, want bus.ErrStreamFull and neither bus.ErrNotAcknowledged nor bus.ErrRefused", err)
	}
	t.Logf("the full stream's refusal answered the Request: %v", err)
}

func TestManyRequestsInFlightOnOneWindowEachTakeTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	const senders = 20
	_, _, client := requestClient(t)
	subject := contracts.LegacyAgentSubject("ses_request_many")
	window := client.WindowUntil(nil)

	timeout := testwait.UntilGiveUp(t)
	var wg sync.WaitGroup
	failures := make(chan error, 2*senders)
	for index := range senders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("many-%d", index)
			request := window.Request(subject, forwardEnvelope(name), bus.RequestOptions{MsgID: bus.ForwardMsgID(name, subject), Timeout: timeout})
			publish := window.PublishAsync(numberedEnvelope(orderedStreamTopic, index))
			if err := <-request; err != nil {
				failures <- fmt.Errorf("request %s: %w", name, err)
			}
			if err := <-publish; err != nil {
				failures <- fmt.Errorf("publish %d: %w", index, err)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
}

func TestProbeAnswersWhetherTheWindowsConnectionStillAnswers(t *testing.T) {
	t.Parallel()
	server, _, client := requestClient(t)
	window := client.WindowUntil(nil)

	if err := window.Probe(testwait.UntilGiveUp(t)); err != nil {
		t.Fatalf("a Probe of a live connection returned %v, want nil", err)
	}

	thaw := server.Freeze(t)
	err := window.Probe(200 * time.Millisecond)
	thaw()
	if !errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a Probe of a silent server returned %v, want ErrUnavailable", err)
	}
	if !client.Connected() {
		t.Fatal("the client lost its connection while frozen; the Probe proves nothing about a silent server")
	}
	if err := window.Probe(testwait.UntilGiveUp(t)); err != nil {
		t.Fatalf("a Probe once the server answers again returned %v, want nil", err)
	}

	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	if err := window.Probe(200 * time.Millisecond); !errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a Probe of a lost connection returned %v, want ErrUnavailable", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAWindowSendsNothingPastItsDeadline(t *testing.T) {
	t.Parallel()
	windows := clocktest.New(time.Now())
	server, _, client := requestClient(t, bus.WithWindowClock(windows))
	subject := contracts.LegacyAgentSubject("ses_window_deadline")
	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})

	deadline := windows.Now().Add(200 * time.Millisecond)
	window := client.WindowUntil(func() time.Time { return deadline })
	item := forwardEnvelope("deadline")
	item.Topic = subject
	sent := make(chan (<-chan error), 1)
	go func() { sent <- window.PublishAsync(item) }()
	armed := testwait.Until(t, "the send's wait for a connection to be armed on the window clock (the last read is the deadlines armed on it)", func() ([]time.Time, bool) {
		select {
		case outcome := <-sent:
			t.Fatalf("the send returned before it armed its wait for a connection on the window clock, and answered %v", answerOf(t, outcome))
		default:
		}
		armed := windows.Armed()
		return armed, len(armed) >= 1
	})
	if !armed[0].Equal(deadline) {
		t.Fatalf("the send's wait for a connection ends at %v on the window clock, want the window's deadline %v", armed, deadline)
	}
	windows.Set(deadline)
	err := answerOf(t, testwait.Receive(t, "the first send to end its wait for a connection", sent))
	if !errors.Is(err, bus.ErrWindowDeadline) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a send whose wait for a connection met the window's deadline answered %v, want ErrWindowDeadline and not ErrUnavailable", err)
	}
	err = answerOf(t, window.Request(subject, forwardEnvelope("deadline-request"), bus.RequestOptions{MsgID: bus.ForwardMsgID("deadline-request", subject), Timeout: time.Second}))
	if !errors.Is(err, bus.ErrWindowDeadline) {
		t.Fatalf("a Request past the window's deadline answered %v, want ErrWindowDeadline", err)
	}

	server.Start(t)
	testwait.Until(t, "the client to reconnect once its server started again", func() (bool, bool) {
		connected := client.Connected()
		return connected, connected
	})
	testwait.Until(t, "every send of the window to have written or given up its message (the last read is how many have not)", func() (int64, bool) {
		unwritten := bus.UnwrittenSends(window)
		return unwritten, unwritten == 0
	})
	if size := client.Connection().Opts.ReconnectBufSize; size != -1 {
		t.Fatalf("the client's connection keeps a reconnect buffer of %d bytes, want none (-1): nats.go would write a send it buffered while reconnecting once the connection is back", size)
	}
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if got := info.State.Subjects[subject]; got != 0 {
		t.Fatalf("the stream holds %d messages the window sent past its deadline, want none", got)
	}

	pinned := windows.Now().Add(time.Hour)
	live := client.WindowUntil(func() time.Time { return pinned })
	liveSent := make(chan (<-chan error), 1)
	go func() { liveSent <- live.PublishAsync(item) }()
	if err := answerOf(t, testwait.Receive(t, "the first send of a window with an hour to its deadline to pin the live connection", liveSent)); err != nil {
		t.Fatalf("a send before the window's deadline answered %v, want nil", err)
	}
	pinned = windows.Now()
	if err := answerOf(t, live.PublishAsync(item)); !errors.Is(err, bus.ErrWindowDeadline) {
		t.Fatalf("a send of a pinned window past its deadline answered %v, want ErrWindowDeadline", err)
	}
}
