package main

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func frameCopy(i int, delivered uint64) orderEvent {
	return orderEvent{kind: orderFramed, copy: i, delivered: delivered}
}

func tooLargeCopy(i int) orderEvent { return orderEvent{kind: orderTooLarge, copy: i} }

func publishCopy(i int) orderEvent { return orderEvent{kind: orderPublished, copy: i} }

func failCopy(i int) orderEvent { return orderEvent{kind: orderPublishFailed, copy: i} }

func replyTo(frame int, notice bool, reply string) orderEvent {
	return orderEvent{kind: orderAnswered, answer: orderAnswer{token: orderToken{frame: frame, notice: notice}, reply: reply}}
}

func withheldTo(frame int, reply, reason string) orderEvent {
	e := replyTo(frame, false, reply)
	e.withheld, e.reason = orderWithheldAnswer, reason
	return e
}

func markedTo(frame int, reply string) orderEvent {
	e := replyTo(frame, false, reply)
	e.withheld = orderWithheldMark
	return e
}

func requireOrderAt(t *testing.T, s orderSequence, at int, want orderCounts) {
	t.Helper()
	after, err := expectedOrderCounts(s.message, s.events)
	if err != nil {
		t.Fatalf("the oracle refused the order: %v", err)
	}
	if got := after[at]; got != want {
		t.Fatalf("after step %d (%v) the oracle counts %+v, want %+v", at, s.events[at], got, want)
	}
	if failure := checkOrder(s, 0); failure != nil {
		t.Fatal(failure)
	}
}

func recordAfter(t *testing.T, s orderSequence, n int) (held, kept int) {
	t.Helper()
	r := newOrderRelay(s.message)
	defer close(r.abandoned)
	for _, e := range s.events[:n] {
		r.step(e)
	}
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	return len(r.run.relay.identities), len(r.relays.forgotten)
}

func requireRecordAfter(t *testing.T, s orderSequence, n, held int) {
	t.Helper()
	if got, _ := recordAfter(t, s, n); got != held {
		t.Fatalf("after %d events the record holds %d messages, want %d", n, got, held)
	}
}

func TestReusedOrderMetricsKeepCountersLocalAndGaugesAbsolute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		message orderMessage
		events  []orderEvent
		want    orderCounts
	}{
		{"an open receipt", orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			{kind: orderRefused, reason: withheldProjectNotHeld},
		}, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, openReceipts: 1, oldestOwed: time.Hour}},
		{"an awaiting receipt", orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0),
		}, orderCounts{sent: 1, awaiting: 1, oldestOwed: time.Hour}},
		{"a refusal reason from another release", orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), withheldTo(0, bus.RelayReplyDone, "reason_of_another_release"),
		}, orderCounts{sent: 1, refused: 1, refusal: "other", acks: 1, awaiting: 1, oldestOwed: time.Hour}},
		{"a refusal with no reason label", orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), markedTo(0, bus.RelayReplyDone),
		}, orderCounts{sent: 1, refused: 1, refusal: "other", acks: 1, awaiting: 1, oldestOwed: time.Hour}},
		{"a stream removal", orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			{kind: orderRemoved}, {kind: orderRelayEnd},
		}, orderCounts{sent: 1, received: 1, streamRemoved: 1, openReceiptsTotal: 1}},
		{"a handover receipt", orderMessage{age: time.Hour, withinBoundary: true, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			replyTo(0, false, bus.RelayReplyNak), {kind: orderRelayEnd},
		}, orderCounts{sent: 1, handoverReceipts: 1, nak: 1, consumerNaks: 1, openReceiptsTotal: 1}},
		{"a stored role receipt", orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, relayReceiptDeliveries), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			replyTo(0, false, bus.RelayReplyDone), {kind: orderRelayEnd}, {kind: orderReceiptResult, result: orderReceiptStored},
		}, orderCounts{sent: 1, redelivered: 1, received: 1, done: 1, roleReceipts: 1, acks: 1}},
		{"a refused role receipt", orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, relayReceiptDeliveries), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			replyTo(0, false, bus.RelayReplyDone), {kind: orderRelayEnd}, {kind: orderReceiptResult, result: orderReceiptRefused},
		}, orderCounts{sent: 1, redelivered: 1, received: 1, done: 1, receiptsRefused: 1, acks: 1}},
		{"an unstored role receipt", orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}}}, []orderEvent{
			frameCopy(0, relayReceiptDeliveries), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			replyTo(0, false, bus.RelayReplyDone), {kind: orderRelayEnd}, {kind: orderReceiptResult, result: orderReceiptUnstored},
		}, orderCounts{sent: 1, redelivered: 1, received: 1, done: 1, receiptsNotStored: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newOrderFixture()
			s := orderSequence{message: row.message, events: row.events}
			if failure := fixture.check(s, 0); failure != nil {
				t.Fatal(failure)
			}
			relay := fixture.relay(row.message)
			defer relay.drain()
			if got := relay.counts(); got != (orderCounts{}) {
				t.Fatalf("before the second order the relay counts %+v, want zero counters and absolute empty gauges", got)
			}
			for _, e := range row.events {
				relay.step(e)
			}
			if got := relay.counts(); got != row.want {
				t.Fatalf("the second order counts %+v, want %+v", got, row.want)
			}
		})
	}
}

// Progress on a taken-over first-handling copy must leave its later done able to complete the
// entry opened by the replacement copy.
func TestAProgressBeforeTheDoneOfATakenOverCopyLeavesItsCompletionCounted(t *testing.T) {
	t.Parallel()
	const hour = time.Hour
	s := orderSequence{message: orderMessage{age: hour, copies: []orderCopy{
		{frame: 0, firstHandling: true}, {frame: 1, firstHandling: true}, {frame: 2, firstHandling: true},
	}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		{kind: orderRestart, priorDelivered: true},
		frameCopy(1, 2), publishCopy(1),
		replyTo(1, false, bus.RelayReplyReceived),
		frameCopy(2, 3), publishCopy(2),
		withheldTo(2, bus.RelayReplyDone, withheldProjectNotHeld),
		replyTo(0, false, bus.RelayReplyProgress), replyTo(1, false, bus.RelayReplyProgress),
		replyTo(0, false, bus.RelayReplyDone),
		replyTo(1, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 11, orderCounts{sent: 3, redelivered: 2, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1, inProgress: 1})
}

// A withheld nak and a session nak through the same forgotten token must each count in either order.
func TestAWithheldNakAndASessionNakThroughOneForgottenTokenEachCount(t *testing.T) {
	t.Parallel()
	edge := withheldTo(0, bus.RelayReplyNak, withheldNotInProject)
	session := replyTo(0, false, bus.RelayReplyNak)
	for _, row := range []struct {
		name    string
		answers []orderEvent
	}{
		{"the edge's nak first", []orderEvent{edge, session}},
		{"the session's nak first", []orderEvent{session, edge}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: append([]orderEvent{
				frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1), {kind: orderProbeSettled},
			}, append(row.answers, orderEvent{kind: orderRelayEnd})...)}
			requireOrderAt(t, s, 6, orderCounts{sent: 2, redelivered: 1, nak: 1, refused: 1, refusal: withheldNotInProject, awaiting: 1, oldestOwed: time.Hour})
		})
	}
}

// A notice whose publish fails after its frame retires must not evict a published token from
// the four-token bound; the oldest copy's done must still count its receipt and completion.
func TestANoticeWhosePublishFailsPushesNoPublishedTokenOutOfTheBound(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{
		{frame: 0}, {frame: 1}, {frame: 2}, {frame: 3}, {frame: 4}, {frame: 4, notice: true},
	}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0), frameCopy(1, 2), publishCopy(1), frameCopy(2, 3), publishCopy(2), frameCopy(3, 4), publishCopy(3),
		{kind: orderRestart, priorDelivered: true},
		frameCopy(4, 5), publishCopy(4),
		frameCopy(5, 0), tooLargeCopy(5),
		replyTo(4, false, bus.RelayReplyNak),
		failCopy(5),
		replyTo(0, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 15, orderCounts{sent: 5, redelivered: 4, received: 1, done: 1, nak: 1})
}

// Three notice-only frames forgotten together must retain the first notice's answerable token.
func TestThreeNoticeOnlyFramesForgottenAtOnceKeepTheFirstNoticesToken(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{
		{frame: 0, notice: true}, {frame: 1, notice: true}, {frame: 2, notice: true},
	}}, events: []orderEvent{
		frameCopy(0, 1), tooLargeCopy(0), publishCopy(0),
		frameCopy(1, 2), tooLargeCopy(1), publishCopy(1),
		frameCopy(2, 3), tooLargeCopy(2), publishCopy(2),
		{kind: orderRestart, priorDelivered: true},
		replyTo(0, true, bus.RelayReplyReceived), replyTo(0, true, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 11, orderCounts{sent: 3, redelivered: 2, refused: 1, refusal: refusalTooLarge})
}

// A whole copy that joins a notice's entry after an edge settlement must count only its receipt;
// the notice's done ends the entry with no completion, so that receipt must stay open.
func TestACopyThatJoinsAnEntryAfterTheEdgesSettlementCountsOnlyItsReceipt(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{
		{frame: 0, notice: true}, {frame: 1}, {frame: 2},
	}}, events: []orderEvent{
		frameCopy(0, 1), tooLargeCopy(0), publishCopy(0),
		replyTo(0, true, bus.RelayReplyReceived),
		{kind: orderRestart, priorDelivered: true},
		frameCopy(1, 2), publishCopy(1),
		withheldTo(1, bus.RelayReplyDone, withheldProjectNotHeld),
		frameCopy(2, 3), publishCopy(2),
		replyTo(2, false, bus.RelayReplyReceived),
		replyTo(0, true, bus.RelayReplyDone),
		replyTo(2, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 12, orderCounts{sent: 3, redelivered: 2, received: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 2,
		openReceipts: 1, oldestOwed: time.Hour})
}

// A copy sent after a live nak must count in nak even when an earlier settlement acknowledged nothing.
func TestACopySentAfterANakFollowingASettlementThatAcknowledgedNothingCountsInNak(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{
		{frame: 0, notice: true}, {frame: 1}, {frame: 2},
	}}, events: []orderEvent{
		frameCopy(0, 1), tooLargeCopy(0), publishCopy(0),
		replyTo(0, true, bus.RelayReplyReceived),
		{kind: orderRestartAtFloor, priorDelivered: true},
		replyTo(0, true, bus.RelayReplyDone),
		frameCopy(1, 1), publishCopy(1),
		replyTo(1, false, bus.RelayReplyNak),
		frameCopy(2, 2), publishCopy(2),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 10, orderCounts{sent: 3, redelivered: 1, nak: 1, refused: 1, refusal: refusalTooLarge, consumerNaks: 1,
		awaiting: 1, oldestOwed: time.Hour})
}

// A withheld done must leave open both the receipt another copy counted and the client's entry; the
// client's own done then closes them with its completion.
func TestAWithheldDoneLeavesTheReceiptOpen(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{
		{frame: 0}, {frame: 1}, {frame: 2, notice: true},
	}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		replyTo(0, false, bus.RelayReplyReceived),
		frameCopy(1, 2), publishCopy(1),
		withheldTo(1, bus.RelayReplyDone, withheldProjectNotHeld),
		{kind: orderRestartAtFloor, priorDelivered: true},
		frameCopy(2, 1), tooLargeCopy(2), publishCopy(2),
		replyTo(2, true, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyDone),
		replyTo(2, true, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 5, orderCounts{sent: 2, redelivered: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1,
		openReceipts: 1, oldestOwed: time.Hour})
	requireOrderAt(t, s, 11, orderCounts{sent: 3, redelivered: 2, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld,
		roleReceipts: 1, acks: 1})
}

// A hand-over through the relay's exit must nak outstanding pulling frames but no paused probe.
func TestAPausedHandOverNaksNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		want   orderCounts
	}{
		{"paused on the probe", []orderCopy{{frame: 0}, {frame: 0, notice: true}},
			[]orderEvent{frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), tooLargeCopy(1), publishCopy(1)},
			orderCounts{sent: 2, redelivered: 1, awaiting: 1, oldestOwed: time.Hour}},
		{"pulling", []orderCopy{{frame: 0}},
			[]orderEvent{frameCopy(0, 1), publishCopy(0)},
			orderCounts{sent: 1, consumerNaks: 1, awaiting: 1, oldestOwed: time.Hour}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: row.copies},
				events: append(row.events, orderEvent{kind: orderHandOver, priorDelivered: true}, orderEvent{kind: orderRelayEnd})}
			requireOrderAt(t, s, len(row.events), row.want)
		})
	}
}

// A whole copy's done must complete the entry its probe's notice opened, with no too_large refusal.
func TestAHeldCopysDoneSettlesTheEntryItsProbesNoticeOpened(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0, firstHandling: true}, {frame: 0, notice: true}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		frameCopy(1, 0), tooLargeCopy(1), publishCopy(1),
		replyTo(0, true, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyDone),
		replyTo(0, true, bus.RelayReplyDone),
		{kind: orderProbeSettled},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 7, orderCounts{sent: 2, redelivered: 1, received: 1, done: 1})
}

// A client's done after an edge settlement must still count its completion and owed role receipt.
func TestAnEntrysDoneAfterTheEdgesSettlementCountsItsCompletion(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 1}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		replyTo(0, false, bus.RelayReplyReceived),
		frameCopy(1, 2), publishCopy(1),
		withheldTo(1, bus.RelayReplyDone, withheldProjectNotHeld),
		replyTo(0, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 6, orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld, roleReceipts: 1, acks: 2})
}

// The copy after an edge's nak must count as redelivered, for a withheld answer and for a bare
// Envoy-Relay-Withheld mark, with which a socket gives a frame back and which counts nothing itself.
func TestTheCopyAfterAnEdgesNakCountsByWhatTheNakCounted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		nak  orderEvent
		want orderCounts
	}{
		{"withheld by Envoy-Relay-Answer", withheldTo(0, bus.RelayReplyNak, withheldNotInProject),
			orderCounts{sent: 2, redelivered: 1, refused: 1, refusal: withheldNotInProject, consumerNaks: 1, awaiting: 1, oldestOwed: time.Hour}},
		{"marked by Envoy-Relay-Withheld alone", markedTo(0, bus.RelayReplyNak),
			orderCounts{sent: 2, redelivered: 1, consumerNaks: 1, awaiting: 1, oldestOwed: time.Hour}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 1}}}, events: []orderEvent{
				frameCopy(0, 1), publishCopy(0), row.nak, frameCopy(1, 2), publishCopy(1), {kind: orderRelayEnd},
			}}
			requireOrderAt(t, s, 4, row.want)
		})
	}
}

// An edge answer to a probe must leave the token answerable by the client, whose later done
// counts the completion and sends the receipt when the probe settles.
func TestAnEdgesAnswerToAProbeCopyLeavesItsTokenAnswerable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		role     bool
		receipts int
	}{
		{"a direct message", false, 0},
		{"a role message", true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: row.role, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
				frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
				replyTo(0, false, bus.RelayReplyReceived),
				withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
				replyTo(0, false, bus.RelayReplyDone),
				{kind: orderProbeSettled},
				{kind: orderRelayEnd},
			}}
			requireOrderAt(t, s, 7, orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld,
				roleReceipts: row.receipts, acks: 1})
		})
	}
}

// An edge answer to one probe copy must leave the client's unanswered copy owed through removal.
func TestAnEdgesAnswerToOneProbeCopyLeavesTheOtherCopyOwed(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
		{kind: orderRemoved},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 5, orderCounts{sent: 2, redelivered: 1, refused: 1, refusal: withheldProjectNotHeld, streamRemoved: 1})
}

// Four sockets withholding a probe copy must leave the client's unanswered copy owed through removal.
func TestFourSocketsWithholdingOneProbeCopyLeaveTheMessageOwed(t *testing.T) {
	t.Parallel()
	edge := withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld)
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
		edge, edge, edge, edge,
		{kind: orderRemoved},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 7, orderCounts{sent: 2, redelivered: 1, refused: 1, refusal: withheldProjectNotHeld, awaiting: 1, oldestOwed: time.Hour})
	requireOrderAt(t, s, 8, orderCounts{sent: 2, redelivered: 1, refused: 1, refusal: withheldProjectNotHeld, streamRemoved: 1})
}

// An entry opened before its copy's failed publish must keep the message owed through removal.
func TestAnEntryOpenedBeforeAFailedPublishKeepsTheMessageOwed(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), replyTo(0, false, bus.RelayReplyReceived), failCopy(0),
		{kind: orderRestart, priorDelivered: true},
		{kind: orderRemoved},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 4, orderCounts{sent: 1, received: 1, streamRemoved: 1, openReceipts: 1})
}

// An answer before a failed publish must prove one send, keeping the message owed after a
// forgotten-token nak closes its entry.
func TestAnAnswerBeforeAFailedPublishCountsTheSend(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), replyTo(0, false, bus.RelayReplyReceived), failCopy(0),
		{kind: orderRestart, priorDelivered: true},
		replyTo(0, false, bus.RelayReplyNak),
		{kind: orderRemoved},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 5, orderCounts{sent: 1, received: 1, nak: 1, streamRemoved: 1, openReceipts: 1})
	if held, kept := recordAfter(t, s, 6); held != 0 || kept != 0 {
		t.Fatalf("after the removal the record holds %d messages and %d forgotten tokens, want none", held, kept)
	}
}

// An ack floor past a message must retain its open entry so a forgotten done can complete it;
// a role message must then send its owed receipt without another acknowledgement.
func TestAnAckFloorPastAMessageKeepsItsOpenEntry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		role     bool
		receipts int
	}{
		{"a direct message", false, 0},
		{"a role message", true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: row.role, age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
				frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
				withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
				replyTo(0, false, bus.RelayReplyReceived),
				{kind: orderProbeSettled},
				{kind: orderRestartPastFloor, priorDelivered: true},
				replyTo(0, false, bus.RelayReplyDone),
				{kind: orderRelayEnd},
			}}
			requireOrderAt(t, s, 8, orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld,
				roleReceipts: row.receipts, acks: 1})
		})
	}
}

// A completed, acknowledged message with no receipt owed must drop its record and forgotten
// token even when the edge settled it before the client's done.
func TestAFinishedRecordGoesWhateverSettledTheMessageFirst(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
		replyTo(0, false, bus.RelayReplyReceived),
		{kind: orderProbeSettled},
		replyTo(0, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 7, orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1})
	if held, kept := recordAfter(t, s, 8); held != 0 || kept != 0 {
		t.Fatalf("after the done the record holds %d messages and %d forgotten tokens, want none", held, kept)
	}
}

// A new receiver must close open entries so a floor can drop them; reconnecting the same
// receiver must retain its entry and record.
func TestAReplacedClientClosesTheSessionsOpenEntries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		kind      orderEventKind
		pastFloor time.Duration
		held      int
	}{
		{"a new receiver", orderClientReplaced, 0, 0},
		{"the same receiver", orderClientReconnected, time.Hour, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
				frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
				withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
				replyTo(0, false, bus.RelayReplyReceived),
				{kind: orderProbeSettled},
				{kind: row.kind},
				{kind: orderRestartPastFloor, priorDelivered: true},
				{kind: orderRelayEnd},
			}}
			counts := orderCounts{sent: 2, redelivered: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1, openReceipts: 1, oldestOwed: time.Hour}
			requireOrderAt(t, s, 7, counts)
			counts.oldestOwed = row.pastFloor
			requireOrderAt(t, s, 8, counts)
			if held, _ := recordAfter(t, s, 9); held != row.held {
				t.Fatalf("after the floor past the message the record holds %d messages, want %d", held, row.held)
			}
		})
	}
}

// A sweep after the relay's acknowledgement must count no removal and retain the record until
// a floor passes it.
func TestASweepAfterTheRelaysAcknowledgementCountsNoRemoval(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
		{kind: orderSwept},
		{kind: orderRestartPastFloor, priorDelivered: true},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 3, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1, awaiting: 1, oldestOwed: time.Hour})
	if held, _ := recordAfter(t, s, 4); held != 1 {
		t.Fatalf("after the sweep the record holds %d messages, want the acknowledged one", held)
	}
	requireOrderAt(t, s, 4, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1})
	if held, _ := recordAfter(t, s, 5); held != 0 {
		t.Fatalf("after the floor read the record holds %d messages, want none", held)
	}
}

// A copy that a session's nak asked for, and that the relay's run had pulled when its message left
// the record with no acknowledgement, counts in nak and not as a redelivery, whatever dropped the
// message. A nak of such a copy asks for the next one again, whichever way it comes, except an
// edge's refusal of a whole copy or its bare mark, neither of which counts as a nak; one after an
// acknowledgement does not.
func TestACopyPulledAfterANakCountsInNakOnceItsMessageIsDropped(t *testing.T) {
	t.Parallel()
	completedLate := []orderEvent{
		frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived), {kind: orderRestart, priorDelivered: true},
		replyTo(0, false, bus.RelayReplyDone), frameCopy(1, 2), publishCopy(1), replyTo(1, false, bus.RelayReplyNak),
	}
	naked := []orderEvent{frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyNak)}
	withheldNoticeNak := replyTo(1, true, bus.RelayReplyNak)
	withheldNoticeNak.withheld, withheldNoticeNak.reason = orderWithheldAnswer, withheldNotInProject
	for _, row := range []struct {
		name        string
		before      []orderEvent
		drop        orderEventKind
		copies      int
		notice      bool
		after       []orderEvent
		redelivered int
	}{
		{"completed late, swept", completedLate, orderSwept, 3, false, nil, 1},
		{"naked alone, removed", naked, orderRemoved, 2, false, nil, 0},
		{"naked alone, swept", naked, orderSwept, 2, false, nil, 0},
		{"naked alone, swept, the next publish fails", naked, orderSwept, 3, false, []orderEvent{frameCopy(1, 2), {kind: orderPublishFailed, copy: 1}}, 0},
		{"naked alone, swept, naked again", naked, orderSwept, 3, false, []orderEvent{frameCopy(1, 2), publishCopy(1), replyTo(1, false, bus.RelayReplyNak)}, 0},
		{"naked alone, swept, then acknowledged", naked, orderSwept, 3, false, []orderEvent{frameCopy(1, 2), publishCopy(1), replyTo(1, false, bus.RelayReplyDone)}, 1},
		{"naked alone, swept, then acknowledged by another path", naked, orderSwept, 2, false, []orderEvent{{kind: orderAckedOutOfBand}}, 1},
		{"naked alone, swept, given back by an edge's bare mark", naked, orderSwept, 3, false, []orderEvent{frameCopy(1, 2), publishCopy(1), markedTo(1, bus.RelayReplyNak)}, 1},
		{"naked alone, swept, its notice naked through an edge that withholds it", naked, orderSwept, 3, true, []orderEvent{frameCopy(1, 2), tooLargeCopy(1), publishCopy(1), withheldNoticeNak}, 0},
		{"naked alone, swept, its whole copy withheld by an edge", naked, orderSwept, 3, false, []orderEvent{frameCopy(1, 2), publishCopy(1), withheldTo(1, bus.RelayReplyNak, withheldNotInProject)}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var copies []orderCopy
			for i := range row.copies {
				copies = append(copies, orderCopy{frame: i, notice: row.notice && i == 1})
			}
			last := row.copies - 1
			s := orderSequence{message: orderMessage{age: time.Hour, copies: copies},
				events: slices.Concat(row.before, []orderEvent{{kind: row.drop}}, row.after, []orderEvent{frameCopy(last, uint64(row.copies)), publishCopy(last)})}
			after, err := expectedOrderCounts(s.message, s.events)
			if err != nil {
				t.Fatalf("the oracle refused the order: %v", err)
			}
			if got := after[len(after)-1].redelivered; got != row.redelivered {
				t.Fatalf("the oracle counts %d redeliveries, want %d", got, row.redelivered)
			}
			if failure := checkOrder(s, 0); failure != nil {
				t.Fatal(failure)
			}
		})
	}
	t.Run("completed late, its stream replaced", func(t *testing.T) {
		t.Parallel()
		r := newOrderRelay(orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 1}, {frame: 2}}})
		defer close(r.abandoned)
		for _, e := range completedLate {
			r.step(e)
		}
		r.relays.presenceSweep("stream-replacing", 1, r.relays.presenceReadStarts())
		r.step(frameCopy(2, 3))
		r.step(publishCopy(2))
		if got, want := r.counts(), (orderCounts{sent: 3, redelivered: 1, received: 1, done: 1, nak: 1, consumerNaks: 1}); got != want {
			t.Fatalf("the relay counts %+v, want %+v", got, want)
		}
	})
}

// A live nak after a retryable receipt failure must make the next copy count in nak, and that
// copy's done must retry the receipt and acknowledge the message.
func TestACopyAfterANakFollowingAFailedReceiptCountsInNak(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, receiptFails: 1, copies: []orderCopy{{frame: 0}, {frame: 1}, {frame: 2}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		replyTo(0, false, bus.RelayReplyReceived), replyTo(0, false, bus.RelayReplyDone),
		frameCopy(1, 2), publishCopy(1),
		replyTo(1, false, bus.RelayReplyReceived), replyTo(1, false, bus.RelayReplyNak),
		frameCopy(2, 3), publishCopy(2),
		replyTo(2, false, bus.RelayReplyReceived), replyTo(2, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 11, orderCounts{sent: 3, redelivered: 1, received: 1, done: 1, nak: 1, roleReceipts: 1, acks: 1, consumerNaks: 2})
}

// A nak through a forgotten token must count after a completion that acknowledged nothing.
func TestANakAfterACompletionThatAcknowledgedNothingCounts(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 1}, {frame: 2}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		replyTo(0, false, bus.RelayReplyReceived),
		{kind: orderRestart, priorDelivered: true},
		replyTo(0, false, bus.RelayReplyDone),
		frameCopy(1, 2), publishCopy(1),
		{kind: orderRestart, priorDelivered: true},
		replyTo(1, false, bus.RelayReplyNak),
		frameCopy(2, 3), publishCopy(2),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 10, orderCounts{sent: 3, redelivered: 1, received: 1, done: 1, nak: 1})
}

// An answer before a failed publish must keep its token answerable so a later done counts.
func TestAnAnswerBeforeAFailedPublishKeepsTheToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		want   orderCounts
	}{
		{"a notice", []orderCopy{{frame: 0, notice: true}}, []orderEvent{
			frameCopy(0, 1), tooLargeCopy(0), replyTo(0, true, bus.RelayReplyReceived), failCopy(0),
			replyTo(0, true, bus.RelayReplyDone),
		}, orderCounts{sent: 1, refused: 1, refusal: refusalTooLarge, acks: 1}},
		{"a whole copy", []orderCopy{{frame: 0}}, []orderEvent{
			frameCopy(0, 1), replyTo(0, false, bus.RelayReplyReceived), failCopy(0),
			{kind: orderRestart, priorDelivered: true},
			replyTo(0, false, bus.RelayReplyDone),
		}, orderCounts{sent: 1, received: 1, done: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: row.copies}, events: append(row.events, orderEvent{kind: orderRelayEnd})}
			requireOrderAt(t, s, len(row.events)-1, row.want)
		})
	}
}

func forgottenFrame(r *orderRelay, events []orderEvent) weak.Pointer[relayFrame] {
	for _, e := range events {
		r.step(e)
	}
	frame := weak.Make(r.frames[0])
	delete(r.frames, 0)
	r.step(orderEvent{kind: orderRestart})
	return frame
}

// A forgotten reply token must retain no frame: collection must free both whole-copy and
// notice-only frames while their tokens remain answerable.
func TestAForgottenTokenKeepsNoFrameAlive(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		copy   orderCopy
		events []orderEvent
	}{
		{"a whole copy", orderCopy{frame: 0}, []orderEvent{frameCopy(0, 1), publishCopy(0)}},
		{"a notice-only copy", orderCopy{frame: 0, notice: true}, []orderEvent{frameCopy(0, 1), tooLargeCopy(0), publishCopy(0)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRelay(orderMessage{role: true, age: time.Hour, copies: []orderCopy{row.copy}})
			defer close(r.abandoned)
			frame := forgottenFrame(r, row.events)
			runtime.GC()
			if frame.Value() != nil {
				t.Fatal("after the restart forgot the frame, the relay still keeps it alive")
			}
			r.relays.framesMu.Lock()
			_, kept := r.relays.forgotten[r.tokens[orderToken{frame: 0, notice: row.copy.notice}]]
			r.relays.framesMu.Unlock()
			if !kept {
				t.Fatal("after the restart forgot the frame, the relay keeps none of its reply tokens")
			}
		})
	}
}

// A receipt built from a forgotten message's kept fields must retain its Dispatch reference
// or first line and the next-holder deadline.
func TestTheKeptFieldsOfARoleMessageMakeItsReceipt(t *testing.T) {
	t.Parallel()
	keptAt := presenceStart.Add(-time.Minute).UnixMilli()
	owed := bus.KeptReceipt{ID: "envoy.receipt." + orderRole + ".m", Key: "k", Role: orderRole}
	for _, row := range []struct {
		name, source, payload, named string
	}{
		{"a message from Dispatch", "dispatch", `{"type":"comment.created","issue_key":"INFRA-1","payload":{"id":"c-1"}}`, "dispatch://INFRA-1/comment/c-1"},
		{"another message", "agent", "the message's body", "The first line of the message is: the summary's first line"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+orderRole, "publish.k")
			item.Source, item.SourceSession, item.Payload, item.KeptAt = row.source, receiptDaemon, row.payload, &keptAt
			item.PayloadSummary = "the summary's first line\nits second line"
			stored := presenceStart.Add(-time.Hour)
			want, wantID, wantDaemon := keptRoleReceipt(owed, item, orderSessionID, stored, presenceStart)
			got, gotID, gotDaemon := keptRoleReceipt(owed, roleReceiptItem(item), orderSessionID, stored, presenceStart)
			got.TraceID, want.TraceID = "", ""
			if !strings.Contains(want.Payload, row.named) {
				t.Fatalf("the message's own receipt %q does not name it by %q", want.Payload, row.named)
			}
			if !reflect.DeepEqual(got, want) || gotID != wantID || gotDaemon != wantDaemon {
				t.Fatalf("the receipt from the kept fields is %+v (%q, %t), want the message's own %+v (%q, %t)", got, gotID, gotDaemon, want, wantID, wantDaemon)
			}
		})
	}
}

// A client's forgotten answer after the listener's refusal acknowledgement must still count:
// done completes the message, while nak leaves it for the next floor to drop and its receipt open
// until the relay ends.
func TestAClientsAnswerAfterRefusesAcknowledgementCountsAsTheTableSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		role  bool
		reply string
		want  orderCounts
	}{
		{"done", false, bus.RelayReplyDone, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, acks: 1}},
		{"done to a role message", true, bus.RelayReplyDone, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, roleReceipts: 1, acks: 1}},
		{"nak", false, bus.RelayReplyNak, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, nak: 1, acks: 1, openReceipts: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: row.role, age: time.Hour, copies: []orderCopy{{frame: 0}}}, events: []orderEvent{
				frameCopy(0, 1), publishCopy(0),
				replyTo(0, false, bus.RelayReplyReceived),
				{kind: orderRestart, priorDelivered: true},
				{kind: orderRefused, reason: withheldProjectNotHeld, acked: true},
				replyTo(0, false, row.reply),
				{kind: orderRestartPastFloor, priorDelivered: true},
				{kind: orderRelayEnd},
			}}
			requireOrderAt(t, s, 5, row.want)
			row.want.openReceiptsTotal, row.want.openReceipts = row.want.openReceipts, 0
			requireOrderAt(t, s, 7, row.want)
			requireRecordAfter(t, s, 7, 0)
		})
	}
}

// A client's first answer after an edge acknowledgement must not unacknowledge the message;
// a later nak, receiver replacement or probe settlement must leave it droppable by the floor, and
// its receipt, which no completion closes, must count at the relay's end.
func TestAClientsAnswerAfterTheEdgesSettlementCountsAsTheTableSays(t *testing.T) {
	t.Parallel()
	withheld := withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld)
	received := replyTo(0, false, bus.RelayReplyReceived)
	floor := orderEvent{kind: orderRestartPastFloor, priorDelivered: true}
	end := orderEvent{kind: orderRelayEnd}
	one := []orderCopy{{frame: 0}}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		at     int
		want   orderCounts
	}{
		{"the client's nak", one, []orderEvent{frameCopy(0, 1), publishCopy(0), withheld, received, replyTo(0, false, bus.RelayReplyNak), floor, end},
			4, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, nak: 1, acks: 1, openReceipts: 1}},
		{"the client replaced", one, []orderEvent{frameCopy(0, 1), publishCopy(0), withheld, received, {kind: orderClientReplaced}, floor, end},
			4, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, acks: 1, openReceipts: 1, oldestOwed: time.Hour}},
		{"through the probe", []orderCopy{{frame: 0}, {frame: 0}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1), withheld, {kind: orderProbeSettled},
			received, replyTo(0, false, bus.RelayReplyNak), floor, end},
			7, orderCounts{sent: 2, redelivered: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, nak: 1, acks: 1, openReceipts: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: row.copies}, events: row.events}
			requireOrderAt(t, s, row.at, row.want)
			last := len(s.events) - 1
			row.want.oldestOwed, row.want.openReceiptsTotal, row.want.openReceipts = 0, 1, 0
			requireOrderAt(t, s, last, row.want)
			requireRecordAfter(t, s, last, 0)
		})
	}
}

// A forgotten done must send one owed receipt when takeover or probe settlement acknowledges
// the message, regardless of whether the done came before that acknowledgement.
func TestACompletionThroughAForgottenTokenSendsOneReceiptAsTheTableSays(t *testing.T) {
	t.Parallel()
	probeCopies := []orderCopy{{frame: 0}, {frame: 1}, {frame: 1}}
	probing := []orderEvent{frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived), frameCopy(1, 2), publishCopy(1), frameCopy(2, 0), publishCopy(2)}
	withheld := withheldTo(1, bus.RelayReplyDone, withheldProjectNotHeld)
	forgottenDone := replyTo(0, false, bus.RelayReplyDone)
	end := orderEvent{kind: orderRelayEnd}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		want   orderCounts
	}{
		{"the role takeover's ack", []orderCopy{{frame: 0}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived),
			{kind: orderRestart, priorDelivered: true}, forgottenDone, {kind: orderAckedOutOfBand}, end},
			orderCounts{sent: 1, received: 1, done: 1, roleReceipts: 1, acks: 1}},
		{"the probe, the done before its settlement", probeCopies, append(slices.Clone(probing), forgottenDone, withheld, orderEvent{kind: orderProbeSettled}, end),
			orderCounts{sent: 3, redelivered: 2, received: 1, done: 1, roleReceipts: 1, acks: 1}},
		{"the probe, the done after its settlement", probeCopies, append(slices.Clone(probing), withheld, orderEvent{kind: orderProbeSettled}, forgottenDone, end),
			orderCounts{sent: 3, redelivered: 2, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, roleReceipts: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{role: true, age: time.Hour, copies: row.copies}, events: row.events}
			last := len(s.events) - 1
			requireOrderAt(t, s, last-1, row.want)
			requireRecordAfter(t, s, last, 0)
		})
	}
}

// A second done during an owed receipt's publish must acknowledge its live frame without
// claiming a second receipt.
func TestASecondDoneWhileTheReceiptIsInFlightSendsNoSecondReceipt(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}, {frame: 0}, {frame: 1}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		frameCopy(1, 0), publishCopy(1),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
		replyTo(0, false, bus.RelayReplyReceived),
		{kind: orderProbeSettled},
		{kind: orderRestartAtFloor, priorDelivered: true},
		frameCopy(2, 3), publishCopy(2),
		replyTo(1, false, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyDone),
		replyTo(1, false, bus.RelayReplyDone),
		{kind: orderReceiptResult, result: orderReceiptStored},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 13, orderCounts{sent: 3, redelivered: 2, received: 1, refused: 1, refusal: withheldProjectNotHeld, done: 1, roleReceipts: 1, acks: 2})
	requireRecordAfter(t, s, 14, 0)
}

// Received before a receiver-changing registration and done after it must count one completion,
// whether the registration forgets the token before done or after it.
func TestPiEnvoysOrderCountsOneCompletion(t *testing.T) {
	t.Parallel()
	answered := []orderEvent{frameCopy(0, 1), publishCopy(0), replyTo(0, false, bus.RelayReplyReceived), {kind: orderClientReplaced}}
	for _, row := range []struct {
		name   string
		copies []orderCopy
		events []orderEvent
		want   orderCounts
	}{
		{"through the live token", []orderCopy{{frame: 0}}, append(slices.Clone(answered), replyTo(0, false, bus.RelayReplyDone), orderEvent{kind: orderRelayEnd}),
			orderCounts{sent: 1, received: 1, done: 1, acks: 1}},
		{"through the forgotten token", []orderCopy{{frame: 0}, {frame: 1}}, append(slices.Clone(answered),
			orderEvent{kind: orderRestart, priorDelivered: true}, replyTo(0, false, bus.RelayReplyDone),
			frameCopy(1, 2), publishCopy(1), replyTo(1, false, bus.RelayReplyDone), orderEvent{kind: orderRelayEnd}),
			orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: row.copies}, events: row.events}
			last := len(s.events) - 1
			requireOrderAt(t, s, last-1, row.want)
			requireRecordAfter(t, s, last, 0)
		})
	}
}

// A probe copy's received after its token's previous entry closed must open a new entry whose
// done counts one completion.
func TestAProbeCopyAnsweredAfterItsTokensEntryClosedCountsOneCompletion(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		frameCopy(1, 0), publishCopy(1),
		{kind: orderRestartAtFloor, priorDelivered: true},
		replyTo(0, false, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyNak),
		replyTo(0, false, bus.RelayReplyReceived),
		replyTo(0, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 8, orderCounts{sent: 2, redelivered: 1, handoverReceipts: 1, nak: 1, done: 1})
}
