package bus

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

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
	testwait.Returns(t, "Stop while the connection retains the write its sender left", sender.Stop)
	if !goroutinetest.Live(child) {
		t.Fatal("the lower publish returned before Stop did, want Stop not to wait for it")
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

type heldAdd struct {
	fastPublisher
	at      int
	reached chan struct{}
	resume  chan struct{}
	handed  int
}

func (p *heldAdd) AddMsg(msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	if p.handed++; p.handed == p.at {
		close(p.reached)
		<-p.resume
	}
	return p.fastPublisher.AddMsg(msg, opts...)
}

//nolint:paralleltest // HoldStalledWrite inspects all goroutine stacks to identify the held writer.
func TestAStopLeavesAFastBatchStalledInAHandOffOnceItsSenderStopped(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	setStreamAllowsBatches(t, owner.Conn, true)
	hold := testnats.StartHandshakeHold(t, url)
	client, err := Connect([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil).(*window)
	batch := &heldAdd{at: 3, reached: make(chan struct{}), resume: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(batch.resume) })
	t.Cleanup(resume)
	w.newFastPublisher = func(js jetstream.JetStream, opts ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		fast, err := newOrbitFastPublisher(js, opts...)
		batch.fastPublisher = fast
		return batch, err
	}
	stop, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	items := internalBatchItems()[:5]
	sends := SenderWithin(stop, w).PublishBatchAsync(t.Context(), AsPublished(items))
	testwait.Receive(t, "the batch to reach its third message", batch.reached)
	thaw := hold.HoldStalledWrite(t, client.Connection())
	t.Cleanup(thaw)
	if t.Failed() {
		return
	}
	resume()
	stalled := testwait.Until(t, "the batch's third message to wait behind the held writer", func() (uint64, bool) {
		for _, id := range goroutinetest.Running("(*Conn).publish(") {
			if trace, live := goroutinetest.Trace(id); live && strings.Contains(trace, ".(*window).publishBatch(") {
				return id, true
			}
		}
		return 0, false
	})
	stopping, stopped := callExitClose(t, w.Stop)
	testwait.Eventually(t, "Stop to wait for the batch while its sender runs", func() bool { return waitsInStop(stopping) })
	cancel()
	testwait.Receive(t, "Stop to leave the batch once its sender stopped", stopped)
	if !goroutinetest.Live(stalled) {
		t.Fatal("the batch's stalled hand-off returned before Stop did, want Stop not to wait for it")
	}
	outcome := <-sends.Outcome
	if outcome.Sent != 3 || !errors.Is(outcome.Err, ErrWindowStopped) {
		t.Fatalf("the batch Stop left = %+v, want Sent 3 and %v", outcome, ErrWindowStopped)
	}
	for i := range items {
		err := answeredAtOnce(t, "an item of the batch Stop left", sends.Answers[i])
		switch {
		case i < outcome.Stored && err != nil,
			i >= outcome.Stored && !errors.Is(err, ErrWindowStopped),
			i >= outcome.Stored && errors.Is(err, ErrUnsent) != (i >= outcome.Sent):
			t.Fatalf("item %d of the batch Stop left at %+v answered %v, want nil below what the stream covered, %v for one handed off and %v around it for the rest", i, outcome, err, ErrWindowStopped, ErrUnsent)
		}
	}
	thaw()
	testwait.Eventually(t, "the stalled hand-off to return once the socket takes it", func() bool { return !goroutinetest.Live(stalled) })
	testwait.Eventually(t, "the left batch to be closed", batch.IsClosed)
	if batch.handed != 3 {
		t.Fatalf("the left batch handed off %d messages, want none after the one it was stalled in", batch.handed)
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
