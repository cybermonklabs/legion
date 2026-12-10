package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// What the size rows send on. The stored topic is one the stream captures, so a publish on it takes
// JetStream; the core topic is a role lane, which takes core NATS; the handoff subject is a Legion
// subject the stream captures, of the kind PublishRetained stores raw bytes on.
const (
	sendSizeStoredTopic = DispatchTopicPrefix + "size-rows"
	sendSizeCoreTopic   = contracts.RoleTopicPrefix + "size-rows"
	sendSizeRole        = "size-rows"
	sendSizeSession     = "ses_size_rows"
	sendSizeHandoff     = "notifications.legion.size-rows.agents." + sendSizeSession
)

// The message ids the size rows' sends store their messages under, each also the Nats-Msg-Id
// header of its message (msgIDHeader): a kept copy of a role message (KeptMsgID), a forward to
// the size rows' session (ForwardMsgID) and the handoff's. sendSizeFrameHeader is a relay frame's
// own header.
var (
	sendSizeKeptID      = KeptMsgID(sizeDedupeKey, sendSizeRole)
	sendSizeHolder      = contracts.LegacyAgentSubject(sendSizeSession)
	sendSizeForwardID   = ForwardMsgID(sizeDedupeKey, sendSizeHolder)
	sendSizeHandoffID   = sizeDedupeKey + ".handoff"
	sendSizeFrameHeader = nats.Header{"Envoy-Test-Frame": []string{"1"}}
)

// sendSizeRig is what every size row sends through: a client owning the stream and a session
// consumers' handle, both reconnecting to a server that is gone, a client of its own for the sends
// that take no context, a publish window pinned to the owning client's connection before that
// connection was lost, and a context that ended before any row began.
type sendSizeRig struct {
	client *Client
	// unbounded is the client the sends that take no context of their own ask (Publish,
	// PublishReportingDuplicate), reconnecting to the same gone server. Their one bound is the
	// client's own publishBound, armed on its clock (WithClock), a fake that each pass of the
	// client's wait for a reconnect moves on by publishBound (WithReconnectWaitTick): a send that
	// waits for its connection has its bound end as it waits, where on the real clock the row would
	// wait the bound out.
	unbounded *Client
	consumers *SessionConsumers
	window    *window
	ended     context.Context
}

// newSendSizeRig starts a server of its own with a max payload of smallMaxPayload
// (startSmallMaxPayloadServer), connects the clients and the session consumers' handle to it, pins
// a window by storing a small envelope through it, and then stops the server. It returns once
// nats.go has reported the pinned connection lost (lifeEnded) and every connection is
// reconnecting, which they go on doing for good (MaxReconnect -1) to a server that never comes
// back.
func newSendSizeRig(t *testing.T) *sendSizeRig {
	t.Helper()
	server, url := startSmallMaxPayloadServer(t)
	client, err := ConnectOwningStream([]string{url}, answered(t, WithName(t.Name()), WithWindowClock(movedAtTheGiveUp(t, clocktest.Held())), WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.Held())))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	consumers, err := ConnectSessionConsumers([]string{url}, 0, nil, answered(t, WithName(t.Name()+"-session-consumers"))...)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	unbounded := serverClient(t, url, WithName(t.Name()+"-unbounded"), WithClock(fake), WithReconnectWaitTick(func() { fake.Advance(publishBound) }))
	connections := []*nats.Conn{client.Connection(), consumers.client.Connection(), unbounded.Connection()}
	for _, conn := range connections {
		if got := conn.MaxPayload(); got != smallMaxPayload {
			t.Fatalf("UNKNOWN: a connection to the server reads a max payload of %d, want the configured %d", got, smallMaxPayload)
		}
	}

	pinned := client.WindowUntil(nil).(*window)
	var stored error
	testwait.Returns(t, "control: the window's first send, a small envelope, to answer", func() {
		stored = <-pinned.PublishAsync(sizeEnvelope(sendSizeStoredTopic, "p"))
	})
	if stored != nil {
		t.Fatalf("control: the window's first send of a small envelope: %v, want it stored", stored)
	}
	lost := pinned.lifeEnded()
	if lost == nil {
		t.Fatal("UNKNOWN: the window's first send left it pinned to no connection")
	}

	server.Stop(t)
	testwait.Receive(t, "nats.go's report that the window's pinned connection was lost", lost)
	testwait.Until(t, "every connection to reconnect to the stopped server", func() (string, bool) {
		statuses := make([]nats.Status, 0, len(connections))
		for _, conn := range connections {
			statuses = append(statuses, conn.Status())
		}
		return fmt.Sprintf("the client's, the session consumers' and the unbounded client's: %v", statuses),
			!slices.ContainsFunc(statuses, func(status nats.Status) bool { return status != nats.RECONNECTING })
	})
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return &sendSizeRig{client: client, unbounded: unbounded, consumers: consumers, window: pinned, ended: ended}
}

// sendSizeRow is one row of TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext.
type sendSizeRow struct {
	// method is the send the row asks, named by its receiver's type, a dot and its name.
	method string
	// how says how the row asks the method and under what conditions.
	how string
	// envelope is the topic of the envelope send carries body as the payload of, and "" for a send
	// whose message data is body itself, a raw write's or a relay frame's.
	envelope string
	// header is the header send puts on its message, which the max payload counts with the data,
	// and nil for none.
	header nats.Header
	// bareFirst is set for a send that checks its message with no header before it judges its
	// transport, and again once the judgement has put header on it (PublishAckWithin, and the sends
	// through it): its refusal of a body past the bound by itself is the first check's, which counts
	// no header.
	bareFirst bool
	// send hands the method body: an envelope's payload, or the data itself for a send of bytes of
	// the caller's own.
	send func(rig *sendSizeRig, body string) error
	// condition is what a send under the row's conditions answers once it is past any size check:
	// ErrReconnecting from its wait for a connection, which an ended context ends at once and the
	// send's own bound ends for a send that takes none, or ErrUnavailable from a window whose
	// pinned connection was lost.
	condition error
}

// dataBytes is the size of the data of the message row's send of body: the envelope's encoding
// (encodedSize), or body itself.
func (row sendSizeRow) dataBytes(t *testing.T, body string) int {
	t.Helper()
	if row.envelope == "" {
		return len(body)
	}
	return encodedSize(t, sizeEnvelope(row.envelope, body))
}

// bodyOf is the body whose message data row's send makes exactly size bytes: the envelope's
// payload (sizedPayload), or the data itself.
func (row sendSizeRow) bodyOf(t *testing.T, size int) string {
	t.Helper()
	if row.envelope != "" {
		return sizedPayload(t, row.envelope, size)
	}
	if size <= 0 {
		t.Fatalf("UNKNOWN: %s's message data of %d bytes holds no byte", row.method, size)
	}
	return strings.Repeat("p", size)
}

// sendSizeRows exercise sends a caller's payload reaches, with separate rows for each transport or
// entry where a method has two.
var sendSizeRows = []sendSizeRow{
	{method: "Client.Publish", how: "with no context of its own, its server gone", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), bareFirst: true, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.unbounded.Publish(sizeEnvelope(sendSizeStoredTopic, body))
	}},
	{method: "Client.PublishWithin", how: "its context ended, its server gone", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), bareFirst: true, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishWithin(rig.ended, sizeEnvelope(sendSizeStoredTopic, body))
	}},
	{method: "Client.PublishReportingDuplicate", how: "with no context of its own, its server gone", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), bareFirst: true, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.unbounded.PublishReportingDuplicate(sizeEnvelope(sendSizeStoredTopic, body))
		return err
	}},
	{method: "Client.PublishReportingDuplicateWithin", how: "its context ended, its server gone", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), bareFirst: true, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishReportingDuplicateWithin(rig.ended, sizeEnvelope(sendSizeStoredTopic, body))
		return err
	}},
	{method: "Client.PublishStoredAck", how: "on a role's kept lane, its context ended, its server gone", envelope: sendSizeCoreTopic, header: msgIDHeader(sendSizeKeptID), condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishStoredAck(rig.ended, KeptRoleSubject(sendSizeRole), sizeEnvelope(sendSizeCoreTopic, body), sendSizeKeptID)
		return err
	}},
	{method: "Client.PublishStoredAs", how: "on a role's kept lane, its context ended, its server gone", envelope: sendSizeCoreTopic, header: msgIDHeader(sendSizeKeptID), condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishStoredAs(rig.ended, KeptRoleSubject(sendSizeRole), sizeEnvelope(sendSizeCoreTopic, body), sendSizeKeptID)
	}},
	{method: "Client.PublishCursorAt", how: "raw data on a role's drain cursor, its context ended, its server gone", header: expectLastSubjectSequence(0), condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishCursorAt(rig.ended, KeptRoleCursorSubject(sendSizeRole), []byte(body), 0)
		return err
	}},
	{method: "Client.PublishRetained", how: "raw data on a Legion subject, its context ended, its server gone", header: msgIDHeader(sendSizeHandoffID), condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishRetained(rig.ended, sendSizeHandoff, []byte(body), sendSizeHandoffID)
		return err
	}},
	{method: "Client.PublishCoreContext", how: "on a role lane, its context ended, its server gone", envelope: sendSizeCoreTopic, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishCoreContext(rig.ended, sendSizeCoreTopic, sizeEnvelope(sendSizeCoreTopic, body))
	}},
	{method: "Client.StartRequestStoredTo", how: "a forward with a window of no time, its server gone", envelope: sendSizeCoreTopic, header: msgIDHeader(sendSizeForwardID), condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		forward, err := rig.client.StartRequestStoredTo(sendSizeHolder, sizeEnvelope(sendSizeCoreTopic, body), sendSizeForwardID, 0)
		if err == nil {
			_, err = forward.Wait()
		}
		return err
	}},
	{method: "Client.StartRequestStoredWithin", how: "a forward whose window has ended, its server gone", envelope: sendSizeCoreTopic, header: msgIDHeader(sendSizeForwardID), condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		// The forward's window reports its deadline, as StartRequestStoredWithin asks, and that
		// deadline has passed.
		window, cancel := context.WithDeadline(context.Background(), time.Time{})
		defer cancel()
		forward, err := rig.client.StartRequestStoredWithin(window, sendSizeHolder, sizeEnvelope(sendSizeCoreTopic, body), sendSizeForwardID)
		if err == nil {
			_, err = forward.Wait()
		}
		return err
	}},
	{method: "Client.PublishEachWithin", how: "its context ended, its server gone", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), bareFirst: true, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishEachWithin(rig.ended, sizeEnvelope(sendSizeStoredTopic, body), nil)
	}},
	{method: "Client.PublishAckWithin", how: "its context ended, its server gone", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), bareFirst: true, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishAckWithin(rig.ended, sizeEnvelope(sendSizeStoredTopic, body))
		return err
	}},
	{method: "Client.PublishAckOn", how: "on JetStream, its context ended, its server gone", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishAckOn(rig.ended, sizeEnvelope(sendSizeStoredTopic, body), true)
		return err
	}},
	{method: "Client.PublishAckOn", how: "on core NATS, its context ended, its server gone", envelope: sendSizeCoreTopic, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishAckOn(rig.ended, sizeEnvelope(sendSizeCoreTopic, body), false)
		return err
	}},
	{method: "window.send", how: "through PublishAsync, its window's connection lost since its first send", envelope: sendSizeStoredTopic, header: sendSizeStoredHeader(), condition: ErrUnavailable, send: func(rig *sendSizeRig, body string) error {
		return <-rig.window.PublishAsync(sizeEnvelope(sendSizeStoredTopic, body))
	}},
	{method: "window.send", how: "through PublishStoredAsync, its window's connection lost since its first send", envelope: sendSizeCoreTopic, header: msgIDHeader(sendSizeKeptID), condition: ErrUnavailable, send: func(rig *sendSizeRig, body string) error {
		return <-rig.window.PublishStoredAsync(KeptRoleSubject(sendSizeRole), sizeEnvelope(sendSizeCoreTopic, body), sendSizeKeptID)
	}},
	{method: "window.request", how: "through Request, its window's connection lost since its first send", envelope: sendSizeCoreTopic, header: msgIDHeader(sendSizeForwardID), condition: ErrUnavailable, send: func(rig *sendSizeRig, body string) error {
		return <-rig.window.Request(sendSizeHolder, sizeEnvelope(sendSizeCoreTopic, body), RequestOptions{MsgID: sendSizeForwardID})
	}},
	{method: "SessionConsumers.Publish", how: "a relay frame, its context ended, its server gone", header: sendSizeFrameHeader, condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.consumers.Publish(rig.ended, &nats.Msg{Subject: DeliverSubject(sendSizeSession), Header: sendSizeFrameHeader, Data: []byte(body)})
	}},
}

// sendSizeStoredHeader is the header a publish of a size row's envelope on the stored topic
// carries: the Nats-Msg-Id the envelope earns on its own topic (storedMsgID).
func sendSizeStoredHeader() nats.Header {
	return msgIDHeader(storedMsgID(sizeEnvelope(sendSizeStoredTopic, "")))
}

// Each send in sendSizeRows refuses a message past the server's max payload, its headers included,
// as ErrTooLarge before it waits for its connection or reads its context. nats.go refuses such a
// message itself
// (nats.ErrMaxPayload, which refused names), but only on the send, after the wait for a reconnect
// and after a JetStream publish has read its context or a core publish was refused on an ended one
// (publishConfirmed), so a message the bus can never send was answered as a bus that did not
// answer whenever the caller's time had run out or the connection was down. A room's sends keep a
// check of their own.
//
// Each row asks one send (sendSizeRows) under conditions that answer it before nats.go is reached:
// the server is stopped once every connection is up, so each connection reconnects to nothing,
// and every context a send takes has already ended. A send that reads that context or waits for
// its connection is answered ErrReconnecting (reconnectWaitEnded): at once for an ended context,
// as a forward's window of no time ends StartRequestStoredTo's wait at once, and at the client's
// own bound (publishBound) for Publish and PublishReportingDuplicate, which take none, on a client
// whose clock the wait moves to that bound (sendSizeRig.unbounded), so no row waits a span of the
// real clock. A publish window's sends were pinned to the connection before it was lost, so a send
// past the window's own checks is answered ErrUnavailable by its pin's check (window.current), and
// nats.go is never asked. So only a size check made before those waits and reads answers
// ErrTooLarge. Each send is asked a body past the bound by itself and, where the send writes a
// header, a body within the bound that the header takes one byte past it; the server takes 64 KiB,
// so no body is larger than that and a byte. Each refusal must name the size of the message it
// checked, its data and header together, against the bound (sizeText), the words nats.go's own
// refusal is named in too (refused). A send that checks its message with no header before it
// judges its transport (bareFirst) refuses a body past the bound by itself at that check, so its
// refusal names the data alone, and its second ask, within the bound but for the header, is the
// one that counts the header the judged transport puts on it. The control of each row is the same
// send of a small body under the same conditions: it is answered by them, and not as too large, so
// a check that refused every send cannot pass. Each send runs on a goroutine of its own under the
// shared give-up (testwait.Returns), and the rows run beside each other.
//
// A publish window reads its own deadline before the size (WindowUntil): the last subtest asks a
// window whose deadline has passed for each of its sends of a body past the bound, and each must be
// answered ErrWindowDeadline, the answer on which a caller stops its batch, and not ErrTooLarge.
func TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext(t *testing.T) {
	t.Parallel()
	rig := newSendSizeRig(t)
	past := strings.Repeat("p", smallMaxPayload+1)
	// sizeAsk is one body a row's send is asked, and the size its message takes against the max
	// payload, data and header together.
	type sizeAsk struct {
		name string
		body string
		size int
	}
	for _, row := range sendSizeRows {
		t.Run(row.method+" "+row.how, func(t *testing.T) {
			t.Parallel()
			header := messageBytes(&nats.Msg{Header: row.header})
			pastHeader := header
			if row.bareFirst {
				pastHeader = 0
			}
			asks := []sizeAsk{{"a body past the bound by itself", past, row.dataBytes(t, past) + pastHeader}}
			if header > 0 {
				asks = append(asks, sizeAsk{"a body within the bound that its header takes past it", row.bodyOf(t, smallMaxPayload+1-header), smallMaxPayload + 1})
			}
			for _, ask := range asks {
				var err error
				testwait.Returns(t, row.method+" of "+ask.name+" to answer", func() { err = row.send(rig, ask.body) })
				if says := sizeText(ask.size, smallMaxPayload); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), says) {
					t.Errorf("%s of %s, %s: %v, want ErrTooLarge saying %q before the send waits for its connection or reads its context",
						row.method, ask.name, row.how, err, says)
				}
			}
			var control error
			testwait.Returns(t, "control: "+row.method+" of a small body to answer", func() { control = row.send(rig, "p") })
			if !errors.Is(control, row.condition) || errors.Is(control, ErrTooLarge) {
				t.Errorf("control: %s of a small body, %s: %v, want %v, the send's own answer to that, and not ErrTooLarge",
					row.method, row.how, control, row.condition)
			}
		})
	}
	t.Run("a publish window past its deadline", func(t *testing.T) {
		t.Parallel()
		spent := rig.client.WindowUntil(func() time.Time { return time.Now().Add(-time.Second) })
		for _, send := range []struct {
			name string
			send func() error
		}{
			{"PublishAsync", func() error { return <-spent.PublishAsync(sizeEnvelope(sendSizeStoredTopic, past)) }},
			{"PublishStoredAsync", func() error {
				return <-spent.PublishStoredAsync(KeptRoleSubject(sendSizeRole), sizeEnvelope(sendSizeCoreTopic, past), sendSizeKeptID)
			}},
			{"Request", func() error {
				return <-spent.Request(sendSizeHolder, sizeEnvelope(sendSizeCoreTopic, past), RequestOptions{MsgID: sendSizeForwardID})
			}},
		} {
			var err error
			testwait.Returns(t, "the spent window's "+send.name+" of a body past the bound to answer", func() { err = send.send() })
			if !errors.Is(err, ErrWindowDeadline) || errors.Is(err, ErrTooLarge) {
				t.Errorf("a publish window's %s of a body past the bound, its deadline passed: %v, want ErrWindowDeadline (WindowUntil) and not ErrTooLarge", send.name, err)
			}
		}
	})
}
