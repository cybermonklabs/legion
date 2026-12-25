package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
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

// A first-handling copy w0 goes out and the client holds its received; a restart forgets w0's
// frame and sends w1, which takes the held received over, and the host's placement sends received
// to w1. The edge withholds w2, and its withheld done settles the message with no completion. The
// client's timer sends progress to w0 and w1, and its done then goes to w0 and w1. A progress is
// no first answer, so w0's done is a done with no received before it, which joins the entry w1's
// received opened and settles it: one completion, whatever the client's timer did. Control: a
// progress that marks a first answer leaves w0's done counting nothing.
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

// A probe sends a whole copy again under its frame, so two copies share one reply token, and the
// probe's settlement forgets the frame. The edge withholds one copy with a nak marked
// Envoy-Relay-Answer: withheld, which counts its refusal and no nak, and the session naks the
// other through the same forgotten token, which counts one nak; in either order each counts. Only
// a nak that counts as a nak sets the forgotten token's nak mark. Controls: any nak sets the mark,
// so the session's nak after the edge's counts nothing; and a mark that stops every later nak
// leaves the edge's refusal after the session's nak uncounted.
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

// Four whole copies go out and a restart forgets their frames, so the relay keeps their four
// tokens. A fifth copy goes out and its pause probe sends it again as a notice; while the notice
// publishes, the session's nak to the whole copy retires the frame, and the notice's publish then
// fails. A token whose publish is in flight stays outside the four-token bound until its result,
// so the oldest token is still held when the session's done to that first copy comes, and it
// counts the receipt and the completion. Control: a notice's token bounded before its publish
// returns pushes the oldest token out, and the done counts nothing.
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

// Three notices go out under three frames and a restart forgets the frames at once. A frame that
// sent only its notice holds one token the session can answer, since its whole copy never went
// out, so the relay keeps all three notices' tokens, and the first notice's done counts its
// too_large refusal. Control: a notice-only frame that keeps its whole copy's token too takes two
// of the four places, and the first notice's done counts nothing.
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

// Notice A is answered received, which opens the client's entry, and a restart forgets A's frame.
// The edge withholds whole copy B, whose withheld done settles the message and counts its refusal
// but closes no entry, since the edge's answer is not the client's. Whole copy C's received joins
// A's entry and counts the receipt; A's done settles the entry, closing C's receipt, and C's done
// counts nothing: the host was handed A. Control: a withheld done that closes the open entry
// makes C's received a new delivery, and A's done then leaves C's receipt open.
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
	requireOrderAt(t, s, 12, orderCounts{sent: 3, redelivered: 2, received: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 2})
}

// A notice's done through a forgotten token settles the message and acknowledges nothing. The
// next copy, after a RestartAtFloor, reaches a closed client, whose nak hands the message back to
// the server, so the copy the server sends again counts in nak, not as a redelivery. Control: an
// after-nak mark set only while the message is unsettled counts that copy redelivered.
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

// Whole copy R1's received opens the client's entry and counts the receipt, and the edge's
// withheld done to R2 settles the message: any settlement closes the open receipt, so none is
// open after it, while the entry R1 opened keeps the message owed. Control: a withheld done that
// leaves the receipt open counts one open receipt after it.
func TestAWithheldDoneClosesTheOpenReceipt(t *testing.T) {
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
	requireOrderAt(t, s, 5, orderCounts{sent: 2, redelivered: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1, oldestOwed: time.Hour})
}

// A hand-over ends the run through the relay's own exit. A run paused on its probe holds no pull,
// so its exit forgets its frames and naks none, and their message reaches the next owner once its
// ack wait passes; a run that is pulling hands each outstanding frame back with a nak. Control: a
// paused run's exit that naks its frames counts a consumer nak at the paused hand-over.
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

// A first-handling whole copy A goes out and the client holds its received; the pause probe sends
// A's frame again as a notice N, which is no first-handling copy, so the client answers it
// received on arrival and joins it to A's entry. N's received is the first first-answer of any
// copy, so it opens the entry, and A's received joins it. A's done settles the entry, and the
// settling answer decides by the kind of copy it goes to: one completion and no refusal. N's done
// counts nothing. Control: a settling answer decided by the kind of copy that opened the entry
// counts a too_large refusal and no completion.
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

// Whole copy W1's received opens the client's entry. The edge withholds W2, and its withheld done
// settles the message and counts its refusal, but it is not the client's answer and closes no
// entry: the message stays owed while the entry is open with no completion counted. The client's
// done to W1 then settles the entry and counts the completion and the role receipt, so a message
// counts both the edge's refusal and the host's completion. Control: a withheld done that closes
// the open entry leaves W1's done counting nothing.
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

// The edge's nak of a frame it withholds, marked Envoy-Relay-Answer: withheld, is no session's
// nak: it counts a refusal, so the copy the server sends after it counts as a redelivery. A bare
// Envoy-Relay-Withheld: true nak counts as a nak, so the copy after it counts in nak. Controls: an
// edge's withheld nak that sets the after-nak mark counts the next copy in nak; a bare-marked nak
// that sets none counts it redelivered.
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
			orderCounts{sent: 2, nak: 1, consumerNaks: 1, awaiting: 1, oldestOwed: time.Hour}},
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

// A probe sends a whole copy again under its frame, so both copies share one reply token. The
// session answers the first copy received, and the edge withholds the second with a withheld done,
// which settles the message, retires the frame and answers its consumer. The edge's answer moves
// no client state of the token and keeps it answerable as a forgotten token, so the session's done
// to the first copy settles the entry it opened and counts the completion. The probe's settlement
// acknowledges the message and, for a role message, sends the role receipt that completion owes:
// the probe reads what the message owes when it settles, not what the edge's answer owed. Controls:
// a live edge answer that retires its token leaves the session's done counting nothing; a probe
// that settles with the receipt decision of its own answer sends no role receipt.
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

// A probe sends a whole copy again under its frame, and the client holds the first copy without
// answering it yet. The edge withholds the second copy with a withheld done, which settles the
// message, but the first copy under the same token has no answer, so the message stays owed, and
// its removal from the stream counts one stream_removed. Control: an edge's answer that marks the
// whole token answered leaves nothing owed, and the removal counts nothing.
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

// The session answers a copy received before its publish returns, which opens the client's entry,
// and the publish then fails. The message is owed while that entry is open with no completion,
// whatever the publish's result, so its removal from the stream counts one stream_removed. Control:
// an owed rule that needs a published copy before an open entry counts leaves the message unowed
// from the received on, and the removal counts nothing.
func TestAnEntryOpenedBeforeAFailedPublishKeepsTheMessageOwed(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), replyTo(0, false, bus.RelayReplyReceived), failCopy(0),
		{kind: orderRestart, priorDelivered: true},
		{kind: orderRemoved},
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 4, orderCounts{received: 1, streamRemoved: 1, openReceipts: 1})
}

// A probe sends a whole copy again under its frame. The session's received to the first copy opens
// the client's entry, the edge withholds the second copy with a withheld done, and the probe's
// settlement acknowledges the message. A RestartAtFloor then reads an ack floor past the message,
// but the entry is still open, so the relay keeps the message's record and its forgotten token, and
// the session's done counts the completion. Control: a floor that drops every settled record below
// it leaves the open entry unowed and the done counting nothing.
func TestAnAckFloorPastAMessageKeepsItsOpenEntry(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
		replyTo(0, false, bus.RelayReplyReceived),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
		{kind: orderProbeSettled},
		{kind: orderRestartPastFloor, priorDelivered: true},
		replyTo(0, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 8, orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1})
}

// A role message's done counts its completion, and its role receipt's publish fails for a reason
// that can pass, so the relay naks the message instead of acknowledging it. The session naks the
// next copy, so the copy after that counts in nak, not as a redelivery, and its done sends the
// receipt and acknowledges the message. Control: a message marked acknowledged when the relay
// decides to answer it, before the receipt's publish, counts the third copy redelivered.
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

// The session's done through a forgotten token counts the completion and acknowledges nothing, so
// the message comes again. A restart forgets the next copy's frame, and the session's nak through
// that forgotten token counts one nak, so the copy after it counts in nak, not as a redelivery.
// Control: a relay that keeps no forgotten token for a completed message that owes no receipt
// leaves the nak counting nothing.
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

// The session answers a copy before its publish returns, which proves the copy reached it, and the
// publish then fails. The answer moved the token to published, so the failed result drops nothing:
// a notice's token keeps its frame, and the notice's done counts its too_large refusal and answers
// the consumer; a whole copy's token is kept when a restart forgets its frame, and its done counts
// the completion. Control: a failed result that drops the token whatever answer came first leaves
// the later done counting nothing.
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
		}, orderCounts{refused: 1, refusal: refusalTooLarge, acks: 1}},
		{"a whole copy", []orderCopy{{frame: 0}}, []orderEvent{
			frameCopy(0, 1), replyTo(0, false, bus.RelayReplyReceived), failCopy(0),
			{kind: orderRestart, priorDelivered: true},
			replyTo(0, false, bus.RelayReplyDone),
		}, orderCounts{received: 1, done: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: row.copies}, events: append(row.events, orderEvent{kind: orderRelayEnd})}
			requireOrderAt(t, s, len(row.events)-1, row.want)
		})
	}
}
