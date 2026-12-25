package main

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

// recordAfter runs the relay through the first n events of s and reads its record: how many
// messages it holds, and how many forgotten reply tokens it keeps.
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

// requireRecordAfter runs the relay through the first n events of s and fails unless its record
// holds held messages.
func requireRecordAfter(t *testing.T, s orderSequence, n, held int) {
	t.Helper()
	if got, _ := recordAfter(t, s, n); got != held {
		t.Fatalf("after %d events the record holds %d messages, want %d", n, got, held)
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
// counts nothing: the host was handed A. B's token has no answer of the client's, and an edge
// answer makes no token seen, so the message stays owed while the relay holds it. Control: a
// withheld done that closes the open entry makes C's received a new delivery, and A's done then
// leaves C's receipt open.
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
		oldestOwed: time.Hour})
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

// A session can hold up to four relay sockets (relaySocketMaxPerSession), each answering each copy
// it withholds, so the edge's answers say nothing of how many copies the client holds: an edge
// answer never makes a whole token seen. The client holds the first copy without answering it,
// and four sockets withhold the probe's second copy with a withheld done each. The token stays
// unseen until the client's own first answer, so the message stays owed through all four answers
// and its removal counts one stream_removed. Control: a token the edge's answers make seen once
// they reach the copies published under it leaves nothing owed after the second answer.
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

// The session answers a copy received before its publish returns, which proves the copy reached
// it: the answer counts the send, and opens the client's entry. The publish then fails, which
// counts nothing more. The message is owed while that entry is open with no completion, so its
// removal from the stream counts one stream_removed. Control: an owed rule that needs a published
// copy before an open entry counts leaves the message unowed from the received on, and the
// removal counts nothing.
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

// An answer before a publish's result proves the copy reached the session, so it counts the send
// once, whatever the result. The publish then fails, a restart forgets the frame, and the session's
// nak through the forgotten token closes the entry: the message was sent and is unsettled, so it
// is owed, its removal counts one stream_removed and leaves the record. Control: a proven copy that
// counts no send leaves the message unowed once its entry closes, kept in the record for good.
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

// A probe sends a whole copy again under its frame. The session's received to the first copy opens
// the client's entry, the edge withholds the second copy with a withheld done, and the probe's
// settlement acknowledges the message. A RestartAtFloor then reads an ack floor past the message,
// but the entry is still open, so the relay keeps the message's record and its forgotten token, and
// the session's done counts the completion. For a role message the completion owes the role
// receipt, and no copy of an acknowledged message comes again, so the done sends it with no second
// acknowledgement. Controls: a floor that drops every settled record below it leaves the open entry
// unowed and the done counting nothing; a completion through a forgotten token that leaves its
// receipt to a next live frame sends none.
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
				replyTo(0, false, bus.RelayReplyReceived),
				withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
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

// A record goes once its message is completed, acknowledged and owes no role receipt, whichever
// came last. The session's received opens the entry, the edge's withheld done to the probe's copy
// settles the message, the probe's settlement acknowledges it, and the session's done then counts
// the completion: the message is finished, so the record holds neither it nor its forgotten token.
// Control: a completion that drops the record only where it settled the message keeps both.
func TestAFinishedRecordGoesWhateverSettledTheMessageFirst(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{age: time.Hour, copies: []orderCopy{{frame: 0}, {frame: 0}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1),
		replyTo(0, false, bus.RelayReplyReceived),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
		{kind: orderProbeSettled},
		replyTo(0, false, bus.RelayReplyDone),
		{kind: orderRelayEnd},
	}}
	requireOrderAt(t, s, 7, orderCounts{sent: 2, redelivered: 1, received: 1, done: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1})
	if held, kept := recordAfter(t, s, 8); held != 0 || kept != 0 {
		t.Fatalf("after the done the record holds %d messages and %d forgotten tokens, want none", held, kept)
	}
}

// A registration of a new delivery epoch whose receiver differs is a new client instance, which
// holds none of the old one's entries, so it closes the session's open entries and their tokens lose
// their first answers. The session's received opens an entry, the edge's withheld done to the
// probe's copy settles the message and the probe's settlement acknowledges it; the client is then
// replaced, so the whole copy has no first answer of the new instance and the message stays owed
// until a floor past the message drops its record. A new epoch of the same receiver, a reconnect,
// closes nothing: the entry stays open, so the message stays owed and the floor keeps its record.
// Control: a relay that closes no entry at a new receiver keeps the message's record past the floor
// after the replacement too.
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
				replyTo(0, false, bus.RelayReplyReceived),
				withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
				{kind: orderProbeSettled},
				{kind: row.kind},
				{kind: orderRestartPastFloor, priorDelivered: true},
				{kind: orderRelayEnd},
			}}
			counts := orderCounts{sent: 2, redelivered: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, acks: 1, oldestOwed: time.Hour}
			requireOrderAt(t, s, 7, counts)
			counts.oldestOwed = row.pastFloor
			requireOrderAt(t, s, 8, counts)
			if held, _ := recordAfter(t, s, 9); held != row.held {
				t.Fatalf("after the floor past the message the record holds %d messages, want %d", held, row.held)
			}
		})
	}
}

// A message that leaves the stream after the relay acknowledged it left by that acknowledgement.
// The edge withholds the only copy with a withheld done, which counts the refusal and acknowledges
// the message; under interest retention the stream then deletes it, and a presence sweep passes
// it before any floor read. The copy's token has no answer of the client's, so the message stays
// owed, but the sweep counts no stream_removed and leaves the record; the floor read then drops it.
// Control: a sweep that counts every owed message it finds removed counts one stream_removed.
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

// The session answers a copy before its publish returns, which proves the copy reached it and
// counts the send, and the publish then fails. The answer moved the token to published, so the
// failed result drops nothing: a notice's token keeps its frame, and the notice's done counts its
// too_large refusal and answers the consumer; a whole copy's token is kept when a restart forgets
// its frame, and its done counts the completion. Control: a failed result that drops the token
// whatever answer came first leaves the later done counting nothing.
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

// A reply token the relay forgets keeps only what its later answers read: the message's record and
// identity, whether its copy was a redelivery, and the role receipt the message may owe, never its
// frame. So once a restart forgets a role message's frame and the test drops its own pointer to it,
// nothing reaches the frame, with its acker and the stored message the acker holds, and a
// collection frees it, while the relay still keeps the token among the forgotten ones. Rows: a
// whole copy, and a copy too large to frame, so the session holds only the notice sent in its
// place. Control: a token that keeps a pointer to its frame keeps the frame alive.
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

// The role receipt a forgotten reply token sends is made from the fields the relay keeps of its
// message (roleReceiptItem), and it is the receipt the whole message makes: for a message from
// Dispatch, which it names by its reference, and for another, which it names by its first line,
// each kept for the next holder at a time it names. Control: kept fields without a Dispatch
// message's payload name no reference.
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

// The session answers received, a restart forgets its token, and the listener withholds the next
// copy itself and acknowledges it, which is the one Ack transition: the message is settled and
// acknowledged and the entry stays open, so the session's done through the forgotten token counts
// the completion and the record drops the finished message, a role message's once its receipt is
// stored; its nak instead counts one nak, leaves the message unowed (the token was answered) and a
// floor past the message drops it. Control: a refuse whose ack drops the message's identity leaves
// the done counting nothing.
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
		{"nak", false, bus.RelayReplyNak, orderCounts{sent: 1, received: 1, refused: 1, refusal: withheldProjectNotHeld, nak: 1, acks: 1}},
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
			requireOrderAt(t, s, 7, row.want)
			requireRecordAfter(t, s, 7, 0)
		})
	}
}

// The edge withholds the copy with a live withheld done, which settles the message and whose
// frame's ack acknowledges it, keeping its token forgotten; the client's received through that
// token counts the receipt and opens an entry and the message stays acknowledged. The client's
// nak then closes the entry (one nak); or the client is replaced, so the token loses its first
// answer and the message is owed again; or the edge withholds the probe's resend and the probe's
// settlement acknowledges it. Either way a floor past the message drops it. Control: a first
// answer that unsettles an acknowledged message keeps it past the floor.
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
			4, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, nak: 1, acks: 1}},
		{"the client replaced", one, []orderEvent{frameCopy(0, 1), publishCopy(0), withheld, received, {kind: orderClientReplaced}, floor, end},
			4, orderCounts{sent: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, acks: 1, oldestOwed: time.Hour}},
		{"through the probe", []orderCopy{{frame: 0}, {frame: 0}}, []orderEvent{
			frameCopy(0, 1), publishCopy(0), frameCopy(1, 0), publishCopy(1), withheld, {kind: orderProbeSettled},
			received, replyTo(0, false, bus.RelayReplyNak), floor, end},
			7, orderCounts{sent: 2, redelivered: 1, refused: 1, refusal: withheldProjectNotHeld, received: 1, nak: 1, acks: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := orderSequence{message: orderMessage{age: time.Hour, copies: row.copies}, events: row.events}
			requireOrderAt(t, s, row.at, row.want)
			last := len(s.events) - 1
			row.want.oldestOwed = 0
			requireOrderAt(t, s, last, row.want)
			requireRecordAfter(t, s, last, 0)
		})
	}
}

// The session's done through a forgotten token completes a role message the relay has not
// acknowledged, so no receipt is claimed and no consumer is answered; the role takeover's ack of
// the redelivered copy is the Ack transition, whose receipt check claims the owed receipt once
// and publishes it with no consumer answer. Through the probe, the forgotten done lands before the
// probe's settlement, whose in-frame check claims the receipt and acknowledges after its result,
// or after it, when the completion's own check claims it: one receipt either way. Control: an
// acknowledgement outside a frame's answer that runs no receipt check sends none.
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

// A role message settled by the edge's withheld done to the probe's resend and acknowledged by
// the probe's settlement gets a copy again after a RestartAtFloor; the client's received joins
// the entry, its done through the forgotten first token completes the acknowledged message, whose
// receipt check claims the receipt, and while that receipt is in flight its done through the live
// copy counts nothing and acknowledges at once with no second claim. One receipt, two acks.
// Control: a claim that marks no receipt in flight claims it again at the second done.
func TestASecondDoneWhileTheReceiptIsInFlightSendsNoSecondReceipt(t *testing.T) {
	t.Parallel()
	s := orderSequence{message: orderMessage{role: true, age: time.Hour, receiptSteps: true, copies: []orderCopy{{frame: 0}, {frame: 0}, {frame: 1}}}, events: []orderEvent{
		frameCopy(0, 1), publishCopy(0),
		frameCopy(1, 0), publishCopy(1),
		replyTo(0, false, bus.RelayReplyReceived),
		withheldTo(0, bus.RelayReplyDone, withheldProjectNotHeld),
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

// In pi-envoy's order, the new client instance answers received through a live token before its
// registration names its new receiver, which closes the entry and clears the token's first answer,
// so its done through the token is a new entry's first answer and settling answer: one completion,
// acknowledged in the frame's answer. When the registration's restart forgets the token first, the
// done through the forgotten token counts the same completion and acknowledges nothing, so the
// next copy is a redelivery whose done counts nothing and acknowledges it. Control: a receiver
// change that keeps the tokens' first answers leaves the done counting nothing.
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

// A pause probe resends a copy under token T before the client answers. The client's received
// through T opens its entry and its nak closes it; the probe's copy reaches the client after that,
// so the client answers it received through T, an answered token whose entry closed, which opens a
// new entry T joins, and its done through T is that entry's settling answer: one completion. A
// RestartAtFloor forgets T after the probe's resend, since the session's live nak through T would
// retire it. Control: a received through an answered token that changes nothing leaves the done
// counting nothing.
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
