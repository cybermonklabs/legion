package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // HoldStalledWrite inspects all goroutine stacks to identify the held writer.
func TestAStoppedWindowRetainsItsAmbiguousWriteAndRetriesTheSameMsgID(t *testing.T) {
	testnats.RequireSocketQueues(t)
	url := testnats.URL(t)
	hold := testnats.StartHandshakeHold(t, url)
	client, err := ConnectOwningStream([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil).(*window)
	warm := contracts.Envelope{Topic: "notifications.dispatch.issue.T-TAIL-WARM.message.created", EventID: "transport-tail-warm", DedupeKey: "transport-tail-warm", Source: "dispatch"}
	if err := testwait.Receive(t, "a first async publish to open the window's acknowledgement inbox", w.PublishAsync(warm)); err != nil {
		t.Fatalf("control: the window's first async publish answered %v", err)
	}
	conn := client.Connection()
	thaw := hold.HoldStalledWrite(t, conn)
	t.Cleanup(thaw)
	if t.Failed() {
		return
	}
	stop, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	sender := SenderWithin(stop, w)
	const topic = "notifications.dispatch.issue.T-TAIL.message.created"
	item := contracts.Envelope{Topic: topic, EventID: "transport-tail-ambiguous", DedupeKey: "transport-tail-ambiguous", Source: "dispatch"}
	called := make(chan (<-chan error), 1)
	caller, returned := callExitClose(t, func() { called <- sender.PublishAsync(item) })
	awaitExitCloseFrame(t, caller, ".(*window).retained(", returned)
	child := testwait.Until(t, "the window's leaf publish to wait behind the held writer", func() (uint64, bool) {
		for _, id := range goroutinetest.Running("(*Conn).publish(") {
			if createdUnder(id, ".(*window).retained.func") {
				return id, true
			}
		}
		return 0, false
	})
	cancel()
	testwait.Receive(t, "PublishAsync to answer its sender's stop without the lower write returning", returned)
	answer := testwait.Receive(t, "the stopped send's outcome channel", called)
	if err := testwait.Receive(t, "the stopped send's uncertain outcome", answer); !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrWindowDeadline) || errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRefused) {
		t.Fatalf("a stopped lower write answered %v, want ErrUnacknowledged and context.Canceled, neither success nor an unsent refusal", err)
	}
	if !goroutinetest.Live(child) {
		t.Fatal("the lower publish returned before the held writer was released")
	}
	later := item
	later.EventID, later.DedupeKey = "must-not-send", "must-not-send"
	if err := testwait.Receive(t, "the stopped window to refuse its later send", sender.PublishAsync(later)); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a later send on the stopped window answered %v, want its stop's error with no write attempted", err)
	}
	closeIt, release, joinTransport := client.CaptureClose()
	joiner, joined := callExitClose(t, joinTransport)
	t.Cleanup(func() {
		thaw()
		release()
		closeIt()
		testwait.ReceiveInCleanup(t, "the ambiguous write's transport join", joined)
	})
	awaitExitCloseFrame(t, joiner, ".(*transportTails).join(", joined)
	release()
	closeIt()
	testwait.Receive(t, "the exact connection's lower write and acknowledgement accounting", joined)
	testwait.Eventually(t, "the exact retained publish goroutine to return", func() bool { return !goroutinetest.Live(child) })

	retry, err := Connect([]string{url}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(retry.Close)
	for range 2 {
		if err := testwait.Receive(t, "the durable retry under its unchanged message ID", retry.WindowUntil(nil).PublishAsync(item)); err != nil {
			t.Fatalf("retry the ambiguous envelope: %v", err)
		}
	}
	info, err := retry.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: topic}, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.State.Subjects[topic]; got != 1 {
		t.Fatalf("the stream holds %d copies under %s after the uncertain send and its same-MsgId retries, want 1 and no later send", got, topic)
	}
	last, err := retry.JS().GetLastMsg(Stream, topic, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	if got := last.Header.Get(nats.MsgIdHdr); got != StoredMsgID(item) {
		t.Fatalf("the stored copy carries message ID %q, want the retried envelope's %q", got, StoredMsgID(item))
	}
}

func TestAStoppedWindowRequestSendsNothingAfterItsSenderStopped(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_stopped_request_%d", time.Now().UnixNano()))
	silent := testnats.Connect(t, url)
	arrived := make(chan *nats.Msg, 1)
	if _, err := silent.ChanSubscribe(subject, arrived); err != nil {
		t.Fatal(err)
	}
	if err := silent.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	w := client.WindowUntil(nil).(*window)
	subscribed, resume := make(chan struct{}), make(chan struct{})
	resumeLeaf := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(resumeLeaf)
	holdHere := func() {
		close(subscribed)
		<-resume
	}
	w.requestSubscribed.Store(&holdHere)
	stop, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	item := contracts.Envelope{EventID: "evt-stopped-request", Topic: subject}
	called := make(chan (<-chan error), 1)
	go func() {
		called <- SenderWithin(stop, w).Request(subject, item, RequestOptions{MsgID: "stopped-request", Timeout: time.Hour})
	}()
	testwait.Receive(t, "the request's leaf to subscribe its inbox before its send", subscribed)
	leaf := testwait.Until(t, "the request's leaf goroutine held after its subscribe", func() (uint64, bool) {
		for _, id := range goroutinetest.Running(".(*window).sendRequest(") {
			if trace, live := goroutinetest.Trace(id); live && strings.Contains(trace, "TestAStoppedWindowRequestSendsNothingAfterItsSenderStopped") {
				return id, true
			}
		}
		return 0, false
	})
	cancel()
	answer := testwait.Receive(t, "Request to answer its sender's stop before its send", called)
	if err := testwait.Receive(t, "the stopped request's outcome", answer); !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a request stopped before its send answered %v, want ErrUnacknowledged and context.Canceled", err)
	}
	resumeLeaf()
	testwait.Eventually(t, "the request leaf's actual return after its sender stopped", func() bool { return !goroutinetest.Live(leaf) })
	if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := silent.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-arrived:
		t.Fatalf("the request leaf sent %s after its sender had stopped waiting", msg.Data)
	default:
	}
}

func TestAWindowAcknowledgementWaitEndsWithItsCapturedConnection(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{hold.URL()}, WithPublishAcknowledgementClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	const topic = "notifications.dispatch.issue.T-ACK.message.created"
	held := hold.Hold(topic)
	t.Cleanup(hold.Release)
	item := contracts.Envelope{Topic: topic, EventID: "transport-tail-ack", DedupeKey: "transport-tail-ack", Source: "dispatch"}
	answer := client.WindowUntil(nil).PublishAsync(item)
	testwait.Receive(t, "the hold to withhold the publish's acknowledgement", held.Withheld())
	closeIt, release, joinTransport := client.CaptureClose()
	t.Cleanup(release)
	closeIt()
	testwait.Returns(t, "the acknowledgement wait to end with its captured connection under a frozen acknowledgement clock", joinTransport)
	if err := testwait.Receive(t, "the withheld publish's answer", answer); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a publish whose connection closed before its acknowledgement answered %v, want ErrUnavailable", err)
	}
}

func TestASenderWithinStopEndsItsWindowsWaitToPin(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
	w := client.WindowUntil(nil).(*window)
	waiting := make(chan struct{})
	entered := sync.OnceFunc(func() { close(waiting) })
	w.connectionWaitEntered.Store(&entered)
	unlock := hold.HoldWriteLock(t, client.Connection())
	t.Cleanup(unlock)
	stop, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	item := contracts.Envelope{Topic: "notifications.dispatch.issue.T-PIN.message.created", EventID: "pin-stop", DedupeKey: "pin-stop", Source: "dispatch"}
	called := make(chan (<-chan error), 1)
	go func() { called <- SenderWithin(stop, w).PublishAsync(item) }()
	testwait.Receive(t, "the send's wait to pin a connection behind the held connection lock", waiting)
	cancel()
	answer := testwait.Receive(t, "PublishAsync to answer its sender's stop while the connection lock still holds its pin", called)
	if err := testwait.Receive(t, "the unpinned send's answer", answer); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrUnavailable) {
		t.Fatalf("a send stopped before its window pinned a connection answered %v, want its stop's error, neither uncertain nor a lost connection", err)
	}
}

func createdUnder(id uint64, frame string) bool {
	for range 8 {
		trace, live := goroutinetest.Trace(id)
		if !live {
			return false
		}
		if strings.Contains(trace, frame) {
			return true
		}
		at := strings.LastIndex(trace, " in goroutine ")
		if at < 0 {
			return false
		}
		number, _, _ := strings.Cut(trace[at+len(" in goroutine "):], "\n")
		parent, err := strconv.ParseUint(strings.TrimSpace(number), 10, 64)
		if err != nil {
			return false
		}
		id = parent
	}
	return false
}
