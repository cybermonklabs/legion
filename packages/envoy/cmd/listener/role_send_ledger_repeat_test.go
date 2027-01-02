package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	freedThird  = "ses_freed_third"
	nextProcess = "process-of-the-next-holder"
)

// keyedRoleAnswer is the part of a role send's answer these tests read.
type keyedRoleAnswer struct {
	status    int
	raw       string
	EventID   string `json:"event_id"`
	Holder    string `json:"holder"`
	Kept      bool   `json:"kept"`
	Duplicate bool   `json:"duplicate"`
}

// publishUnder sends message to role under the caller's key, as the Legion daemon sends a notice it may send again.
func (rig *crashRig) publishUnder(role, key, message string) keyedRoleAnswer {
	rig.t.Helper()
	fields := roleMessage(role, crashSender, message)
	fields["dedupe_key"] = key
	body, err := json.Marshal(fields)
	if err != nil {
		rig.t.Fatal(err)
	}
	recorder := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
	answer := keyedRoleAnswer{status: recorder.Code, raw: recorder.Body.String()}
	if recorder.Code == http.StatusOK || recorder.Code == http.StatusAccepted {
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			rig.t.Fatalf("decode the publish answer %s: %v", answer.raw, err)
		}
	}
	return answer
}

// copiesOfMessage lists, as "event key", every copy of message stored on session's own subject, whatever key it went
// out under: a forward under the caller's key and a hand-over's forward of a takeover's copy are both copies.
func (rig *crashRig) copiesOfMessage(sessionID, message string) []string {
	rig.t.Helper()
	var copies []string
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(sessionID)) {
		if stored.item.PayloadSummary == message {
			copies = append(copies, stored.item.EventID+" "+stored.item.DedupeKey)
		}
	}
	return copies
}

func (rig *crashRig) requireOneCopy(sessionID, message, when string) {
	rig.t.Helper()
	if copies := rig.copiesOfMessage(sessionID, message); len(copies) != 1 {
		rig.t.Fatalf("%s holds %d copies of %q %s: %v; want one", sessionID, len(copies), message, when, copies)
	}
}

// stops stops session cleanly, as freedStops stops the freed holder.
func (rig *crashRig) stops(sessionID string, standIn *sessionStandIn) {
	rig.t.Helper()
	stopSession(rig.t, rig.mux, sessionID, "")
	awaitConsumerDeletes(rig.t, rig.deps.consumers, "the stop of "+sessionID+" returns")
	awaitConsumerGone(rig.t, rig.consumers, sessionID, "after its clean stop")
	standIn.close()
	rig.awaitNotLive(sessionID)
}

func requireForwardedTo(t *testing.T, what string, answer keyedRoleAnswer, holder string) {
	t.Helper()
	if answer.status != http.StatusOK || answer.Holder != holder || answer.Kept || answer.Duplicate {
		t.Fatalf("%s answered %d %s; want 200, forwarded to %s, not kept and no duplicate", what, answer.status, answer.raw, holder)
	}
}

func requireRepeatOf(t *testing.T, what string, answer keyedRoleAnswer, holder, eventID string) {
	t.Helper()
	if answer.status != http.StatusOK || answer.Holder != holder || answer.Kept || !answer.Duplicate || answer.EventID != eventID {
		t.Errorf("%s answered %d %s; want 200, a duplicate of %s held by %s", what, answer.status, answer.raw, eventID, holder)
	}
}

// unreadUnder sends message under key to the holder of the freed role, which does not read it, and the holder gives
// the role back and stops. The role is then free.
func unreadUnder(t *testing.T, rig *crashRig, key, message string) keyedRoleAnswer {
	t.Helper()
	holder := rig.freedHolds(crashAnswerReceived)
	first := rig.publishUnder(freedRole, key, message)
	requireForwardedTo(t, "the first send under the key", first, freedHolder)
	crashAwaitEvents(t, holder, []string{first.EventID}, nil, "the holder, which does not read it")
	requireStatus(t, rig.givesBack(freedHolder, freedRole, freedProcess), http.StatusOK, "the hand-back")
	rig.freedStops(holder)
	rig.requireHeldBy("", "after the hand-back")
	return first
}

// handedOverUnder sends a message under key to the holder of the freed role, which does not read it. The holder gives
// the role back and stops, the next session claims the role, and the hand-over forwards the unread message to it.
func handedOverUnder(t *testing.T, key, message string, answer func(relayedFrame) []string) (*crashRig, *sessionStandIn, keyedRoleAnswer) {
	t.Helper()
	rig := newCrashRig(t)
	first := unreadUnder(t, rig, key, message)
	next := rig.relayed(freedNext, answer)
	requireStatus(t, rig.claimThrough(rig.mux, freedNext, freedRole, nextProcess), http.StatusOK, freedNext+"'s claim of "+freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	crashAwaitEvents(t, next, []string{first.EventID}, nil, "the next holder, handed the message its former holder did not read")
	rig.requireOneCopy(freedNext, message, "after the hand-over (UNKNOWN: a precondition)")
	return rig, next, first
}

// nextHolderHandsOn has the next holder, which did not read what it was handed, give the role back and stop, and the
// third session claim the role.
func (rig *crashRig) nextHolderHandsOn(next *sessionStandIn, handover bool) *sessionStandIn {
	rig.t.Helper()
	requireStatus(rig.t, rig.givesBack(freedNext, freedRole, nextProcess), http.StatusOK, "the next holder's hand-back")
	rig.stops(freedNext, next)
	rig.requireHeldBy("", "after the next holder's hand-back")
	third := rig.relayed(freedThird, answerDone)
	rig.claim(rig.mux, freedThird, freedRole)
	if handover {
		rig.sweep(rig.cfg(), freedRole)
		rig.sweep(rig.cfg(), freedRole)
	}
	return third
}

// TestARoleSendUnderAKeyThatTheHandOverForwardedToTheNextHolderIsARepeat: a holder ends without reading a message under
// a caller's key, and the hand-over forwards it to the role's next holder. The caller sends the message again under the
// same key. The send is a repeat of the copy the next holder holds, and the next holder holds one copy, not two.
func TestARoleSendUnderAKeyThatTheHandOverForwardedToTheNextHolderIsARepeat(t *testing.T) {
	t.Parallel()
	key, message := "handed-over-"+id.New(), "a notice under its key "+id.New()
	rig, next, first := handedOverUnder(t, key, message, answerDone)
	again := rig.publishUnder(freedRole, key, message)
	requireRepeatOf(t, "the send again under the key", again, freedNext, first.EventID)
	rig.throughHandover(next, freedNext, freedRole)
	rig.requireOneCopy(freedNext, message, "after the send again under the key")
}

// TestARoleSendUnderANewKeyAfterAHandOverReachesTheNextHolder is a control: a send under another key is a new message.
func TestARoleSendUnderANewKeyAfterAHandOverReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	rig, next, _ := handedOverUnder(t, "handed-over-"+id.New(), "a notice under its key "+id.New(), answerDone)
	other, message := "new-key-"+id.New(), "a notice under a new key "+id.New()
	fresh := rig.publishUnder(freedRole, other, message)
	requireForwardedTo(t, "the send under a new key", fresh, freedNext)
	crashAwaitEvents(t, next, []string{fresh.EventID}, nil, "the next holder, sent a message under a new key")
	rig.requireOneCopy(freedNext, message, "after the send under a new key")
}

// TestARoleSendUnderAKeyThatTheFormerHolderReadReachesTheNextHolderOnce is a control: the former holder read the
// message, so nothing is handed over, and the next holder never got it. The send again under the key reaches it once.
func TestARoleSendUnderAKeyThatTheFormerHolderReadReachesTheNextHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	key, message := "read-"+id.New(), "a notice under its key "+id.New()
	holder := rig.freedHolds(answerDone)
	first := rig.publishUnder(freedRole, key, message)
	requireForwardedTo(t, "the first send under the key", first, freedHolder)
	for _, frame := range crashAwaitEvents(t, holder, []string{first.EventID}, nil, "the holder, which reads it") {
		awaitAcked(t, rig.consumers, freedHolder, frame.seq)
	}
	requireStatus(t, rig.givesBack(freedHolder, freedRole, freedProcess), http.StatusOK, "the hand-back")
	rig.freedStops(holder)
	rig.requireHeldBy("", "after the hand-back")
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	if handed := rig.throughHandover(next, freedNext, freedRole); len(handed) != 0 {
		t.Fatalf("UNKNOWN: the hand-over gave the next holder %v, want nothing: its former holder read the message", frameEvents(handed))
	}
	again := rig.publishUnder(freedRole, key, message)
	requireForwardedTo(t, "the send again under the key, to a holder that never got it", again, freedNext)
	crashAwaitEvents(t, next, []string{again.EventID}, nil, "the next holder, sent the message again under its key")
	rig.throughHandover(next, freedNext, freedRole)
	rig.requireOneCopy(freedNext, message, "after the send again under the key")
}

// handOverHeld turns the hand-over of the freed role's kept lane off until the returned func turns it back on.
func handOverHeld(t *testing.T, rig *crashRig) func() {
	t.Helper()
	var skip atomic.Bool
	skip.Store(true)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(role string) bool { return role == freedRole && skip.Load() }})
	return func() { skip.Store(false) }
}

// takeoverCopiesHeld makes each takeover pass of the freed role stop before its first copy until the returned func
// lets the copies through. A stopped pass keeps its record where it stopped, so the next pass copies the same frame.
func takeoverCopiesHeld(t *testing.T, rig *crashRig) func() {
	t.Helper()
	var held atomic.Bool
	held.Store(true)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{beforeCopy: func(role, _ string, _ uint64) error {
		if role == freedRole && held.Load() {
			return errors.New("the test holds the takeover's copies")
		}
		return nil
	}})
	return func() { held.Store(false) }
}

// TestAHandOverAfterARoleSendUnderTheSameKeyGivesTheNextHolderNoSecondCopy: the former holder did not read a message
// under a caller's key. Before the hand-over runs, the caller sends the message again and it reaches the next holder.
// The hand-over then finds the next holder's copy and forwards nothing.
func TestAHandOverAfterARoleSendUnderTheSameKeyGivesTheNextHolderNoSecondCopy(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	key, message := "sent-first-"+id.New(), "a notice under its key "+id.New()
	first := unreadUnder(t, rig, key, message)
	handOver := handOverHeld(t, rig)
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	again := rig.publishUnder(freedRole, key, message)
	requireForwardedTo(t, "the send again under the key, before the hand-over", again, freedNext)
	crashAwaitEvents(t, next, []string{again.EventID}, nil, "the next holder, sent the message again before the hand-over")
	handOver()
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	if kept := rig.kept(freedRole); len(kept) != 1 || kept[0] != first.EventID {
		t.Fatalf("UNKNOWN: role %s's kept lane holds %v, want the copy of the unread %s that the hand-over judges", freedRole, kept, first.EventID)
	}
	rig.throughHandover(next, freedNext, freedRole)
	rig.requireOneCopy(freedNext, message, "after the hand-over that followed the send")
}

// TestARoleSendUnderAKeyThatTwoHandOversCarriedToTheThirdHolderIsARepeat: the message goes unread through two holders,
// and each hand-over forwards it on. The key that the message first went out under reaches the third holder with it,
// so a send again under that key is a repeat of the third holder's copy.
func TestARoleSendUnderAKeyThatTwoHandOversCarriedToTheThirdHolderIsARepeat(t *testing.T) {
	t.Parallel()
	key, message := "two-hand-overs-"+id.New(), "a notice under its key "+id.New()
	rig, next, first := handedOverUnder(t, key, message, crashAnswerReceived)
	third := rig.nextHolderHandsOn(next, true)
	crashAwaitEvents(t, third, []string{first.EventID}, nil, "the third holder, handed the message twice unread")
	rig.requireOneCopy(freedThird, message, "after the second hand-over (UNKNOWN: a precondition)")
	again := rig.publishUnder(freedRole, key, message)
	requireRepeatOf(t, "the send again under the key, after two hand-overs", again, freedThird, first.EventID)
	rig.throughHandover(third, freedThird, freedRole)
	rig.requireOneCopy(freedThird, message, "after the send again under the key")
}

// TestASecondHandOverAfterARoleSendUnderTheSameKeyGivesTheThirdHolderNoSecondCopy: the message goes unread through
// two holders. The caller's send again under its key reaches the third holder before the second hand-over runs, and
// that hand-over then forwards nothing.
func TestASecondHandOverAfterARoleSendUnderTheSameKeyGivesTheThirdHolderNoSecondCopy(t *testing.T) {
	t.Parallel()
	key, message := "two-hand-overs-sent-first-"+id.New(), "a notice under its key "+id.New()
	rig, next, _ := handedOverUnder(t, key, message, crashAnswerReceived)
	handOver := handOverHeld(t, rig)
	third := rig.nextHolderHandsOn(next, false)
	again := rig.publishUnder(freedRole, key, message)
	requireForwardedTo(t, "the send again under the key, before the second hand-over", again, freedThird)
	crashAwaitEvents(t, third, []string{again.EventID}, nil, "the third holder, sent the message again before the second hand-over")
	handOver()
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.throughHandover(third, freedThird, freedRole)
	rig.requireOneCopy(freedThird, message, "after the second hand-over that followed the send")
}

// TestAFrameThatPointsAtATakeoversCopyOfAnotherKeyIsHandedOverAsItsOwnMessage: a writer other than the listener
// stores a frame on the next holder's subject that has the handed-over message's text and a pointer to the takeover's
// copy of it, under a key of its own. The pointer does not name the frame's key, so the next hand-over does not link
// the frame to the first key: the third holder gets both the handed-over message and the frame.
func TestAFrameThatPointsAtATakeoversCopyOfAnotherKeyIsHandedOverAsItsOwnMessage(t *testing.T) {
	t.Parallel()
	key, message := "pointed-at-"+id.New(), "a notice under its key "+id.New()
	rig, next, first := handedOverUnder(t, key, message, crashAnswerReceived)
	subject := contracts.LegacyAgentSubject(freedNext)
	var handed storedEnvelope
	for _, stored := range rig.stored(subject) {
		if stored.item.PayloadSummary == message {
			handed = stored
		}
	}
	read, err := readStoredAt(rig.ctx, rig.harness.client, subject, handed.seq)
	if err != nil || read.Keep.From == 0 {
		t.Fatalf("UNKNOWN: the hand-over's forward at %d names no takeover's copy (%d, %v)", handed.seq, read.Keep.From, err)
	}
	forged := handed.item
	forged.EventID = "evt-" + id.New()
	forged.DedupeKey = roleForwardDedupePrefix + "forged-" + id.New()
	if _, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Data: marshalListenerEnvelope(t, forged),
		Header: natsgo.Header{bus.KeptFromHeader: {strconv.FormatUint(read.Keep.From, 10)}}}, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("publish the frame that points at the takeover's copy: %v", err)
	}
	crashAwaitEvents(t, next, []string{forged.EventID}, nil, "the next holder, which does not read the frame")
	third := rig.nextHolderHandsOn(next, true)
	got := crashAwaitEvents(t, third, []string{first.EventID, forged.EventID}, nil, "the third holder, handed the message and the frame")
	got = append(got, rig.throughHandover(third, freedThird, freedRole)...)
	crashRequireOneEach(t, "what the third holder received", eventsOf(got), []string{first.EventID, forged.EventID})
}

// TestANoticeKeptForAVacantRoleAfterItsTakeoverReachesTheNextHolderOnce: the holder ends with a message unread, the
// takeover copies it to the role's kept lane while no session holds the role, and then the caller's send again under
// its key is kept too. The next holder gets one copy of the message.
func TestANoticeKeptForAVacantRoleAfterItsTakeoverReachesTheNextHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	key, message := "vacant-after-"+id.New(), "a notice under its key "+id.New()
	first := unreadUnder(t, rig, key, message)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	again := rig.publishUnder(freedRole, key, message)
	if again.status != http.StatusAccepted || !again.Kept {
		t.Fatalf("UNKNOWN: the send again under the key to the vacant role answered %d %s, want it kept", again.status, again.raw)
	}
	if kept := rig.kept(freedRole); len(kept) != 2 || kept[0] != first.EventID || kept[1] != again.EventID {
		t.Fatalf("UNKNOWN: role %s's kept lane holds %v, want the takeover's copy of %s and then the kept send %s", freedRole, kept, first.EventID, again.EventID)
	}
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.throughHandover(next, freedNext, freedRole)
	rig.requireOneCopy(freedNext, message, "after the hand-over of both kept copies")
}

// TestANoticeKeptForAVacantRoleBeforeItsTakeoverReachesTheNextHolderOnce is the row above in the other order: the
// caller's send again under its key is kept before the takeover copies the unread message to the kept lane. The
// takeover pass that the hand-back starts in the background is held until the send is kept, so the order is fixed.
func TestANoticeKeptForAVacantRoleBeforeItsTakeoverReachesTheNextHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	copies := takeoverCopiesHeld(t, rig)
	key, message := "vacant-before-"+id.New(), "a notice under its key "+id.New()
	first := unreadUnder(t, rig, key, message)
	again := rig.publishUnder(freedRole, key, message)
	if again.status != http.StatusAccepted || !again.Kept {
		t.Fatalf("UNKNOWN: the send again under the key to the vacant role answered %d %s, want it kept", again.status, again.raw)
	}
	if kept := rig.kept(freedRole); len(kept) != 1 || kept[0] != again.EventID {
		t.Fatalf("UNKNOWN: role %s's kept lane holds %v while the takeover's copies are held, want only the kept send %s", freedRole, kept, again.EventID)
	}
	copies()
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	if kept := rig.kept(freedRole); len(kept) != 2 || kept[0] != again.EventID || kept[1] != first.EventID {
		t.Fatalf("UNKNOWN: role %s's kept lane holds %v, want the kept send %s and then the takeover's copy of %s", freedRole, kept, again.EventID, first.EventID)
	}
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.throughHandover(next, freedNext, freedRole)
	rig.requireOneCopy(freedNext, message, "after the hand-over of both kept copies")
}

// watchedLedger tells when the ledger answers verdict for one pair.
type watchedLedger struct {
	dedupe.Ledger
	key, sessionID string
	verdict        dedupe.Verdict
	seen           chan struct{}
	once           sync.Once
}

func (l *watchedLedger) Attempt(dedupeKey, sessionID string, intended ...dedupe.Forward) (dedupe.Attempt, error) {
	attempt, err := l.Ledger.Attempt(dedupeKey, sessionID, intended...)
	if err == nil && dedupeKey == l.key && sessionID == l.sessionID && attempt.Verdict == l.verdict {
		l.once.Do(func() { close(l.seen) })
	}
	return attempt, err
}

// TestAHandOverWaitsForARoleSendThatIsForwardingTheSameMessage: the former holder did not read a message under a
// caller's key, and the caller's send again under the key is forwarding it to the next holder when the hand-over
// reaches the takeover's copy. The hand-over forwards nothing while the send's forward is open, and nothing after it.
func TestAHandOverWaitsForARoleSendThatIsForwardingTheSameMessage(t *testing.T) {
	t.Parallel()
	key, message := "racing-"+id.New(), "a notice under its key "+id.New()
	// The rig's lanes all ask the watched ledger: a drain that started before the next claim walks the takeover's
	// copy with its own copy of the configuration, and the sweeps then leave the role to it.
	watched := &watchedLedger{key: contracts.CallerKeyPrefix + key, sessionID: freedNext, verdict: dedupe.InFlight, seen: make(chan struct{})}
	rig := newCrashRig(t, crashLedger(func(ledger dedupe.Ledger) dedupe.Ledger {
		watched.Ledger = ledger
		return watched
	}))
	unreadUnder(t, rig, key, message)
	handOver := handOverHeld(t, rig)
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	held, release := rig.holdForwardOf(func(item contracts.Envelope) bool { return item.KeptAt == nil && item.PayloadSummary == message })
	answered := make(chan keyedRoleAnswer, 1)
	go func() { answered <- rig.publishUnder(freedRole, key, message) }()
	testwait.Receive(t, "the send again under the key to reach its forward", held)
	handOver()
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		sweepOnce(rig.ctx, rig.cfg())
		sweepOnce(rig.ctx, rig.cfg())
	}()
	testwait.Receive(t, "the hand-over to meet the send's open attempt at the pair", watched.seen)
	if copies := rig.copiesOfMessage(freedNext, message); len(copies) != 0 {
		t.Fatalf("the next holder holds %v while the send's forward is open, want nothing yet", copies)
	}
	release()
	sent := testwait.Receive(t, "the send again under the key to answer", answered)
	requireForwardedTo(t, "the send again under the key", sent, freedNext)
	testwait.Receive(t, "the sweeps to return", swept)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.throughHandover(next, freedNext, freedRole)
	rig.requireOneCopy(freedNext, message, "after the send and the hand-over")
}

// TestARoleSendWaitsWhileAnotherPodForwardsItsMessageToTheHolder: another pod of the machine holds the delivery
// ledger's attempt at the pair of the key and the holder, so its forward may still land. The send forwards nothing
// while that attempt holds, and forwards once the other pod gives its attempt up.
func TestARoleSendWaitsWhileAnotherPodForwardsItsMessageToTheHolder(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.idle(rig.cfg(), freedRole)
	key, message := "other-pod-"+id.New(), "a notice another pod is forwarding "+id.New()
	pair := contracts.CallerKeyPrefix + key
	machine := "machine-" + id.New()
	watched := &watchedLedger{Ledger: testDeliveryLedger(t, rig.harness.client.Conn, machine, "boot-this-pod"),
		key: pair, sessionID: freedNext, verdict: dedupe.Deferred, seen: make(chan struct{})}
	rig.harness.config.ledger = watched
	podA := testDeliveryLedger(t, rig.harness.client.Conn, machine, "boot-pod-a")
	attempt, err := podA.Attempt(pair, freedNext)
	if err != nil || attempt.Verdict != dedupe.Proceed {
		t.Fatalf("UNKNOWN: pod A's attempt answered %v (%v), want it to proceed", attempt.Verdict, err)
	}
	answered := make(chan keyedRoleAnswer, 1)
	go func() { answered <- rig.publishUnder(freedRole, key, message) }()
	testwait.Receive(t, "the send to meet pod A's attempt at the pair", watched.seen)
	if copies := rig.copiesOfMessage(freedNext, message); len(copies) != 0 {
		t.Fatalf("the send forwarded %v while pod A's attempt held the pair, want nothing", copies)
	}
	if err := podA.Clear(attempt); err != nil {
		t.Fatalf("UNKNOWN: pod A's clear of its attempt: %v", err)
	}
	sent := testwait.Receive(t, "the send to answer once pod A gave its attempt up", answered)
	requireForwardedTo(t, "the send after pod A gave its attempt up", sent, freedNext)
	crashAwaitEvents(t, next, []string{sent.EventID}, nil, "the holder, once pod A gave its attempt up")
	rig.requireOneCopy(freedNext, message, "after pod A gave its attempt up")
}

// TestARoleSendForwardsWhenTheDeliveryLedgerCannotBeRead is a control: the ledger's outage leaves the send as it was,
// and the send's own attempt logs the outage, with its role.
func TestARoleSendForwardsWhenTheDeliveryLedgerCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.idle(rig.cfg(), freedRole)
	rig.harness.config.ledger = unavailableLedger{}
	sent := rig.publishUnder(freedRole, "no-ledger-"+id.New(), "a notice while the ledger is down")
	requireForwardedTo(t, "the send while the ledger is down", sent, freedNext)
	crashAwaitEvents(t, next, []string{sent.EventID}, nil, "the holder, while the ledger is down")
	requireLedgerLine(t, rig, "")
}

func requireLedgerLine(t *testing.T, rig *crashRig, holds string) {
	t.Helper()
	for line := range strings.Lines(rig.harness.logs.String()) {
		if strings.Contains(line, `"msg":"`+ledgerUnavailableLine+`"`) && strings.Contains(line, `"operation":"attempt"`) &&
			strings.Contains(line, `"role":"`+freedRole+`"`) && strings.Contains(line, holds) {
			return
		}
	}
	t.Fatalf("the send logged no %q for its attempt at role %s holding %q:\n%s", ledgerUnavailableLine, freedRole, holds, rig.harness.logs.String())
}

// stalledLedger holds its first answer for one pair until release closes, and closes answered once it gave it.
type stalledLedger struct {
	dedupe.Ledger
	key, sessionID             string
	stalled, release, answered chan struct{}
	once                       sync.Once
}

func (l *stalledLedger) Attempt(dedupeKey, sessionID string, intended ...dedupe.Forward) (dedupe.Attempt, error) {
	if dedupeKey == l.key && sessionID == l.sessionID {
		first := false
		l.once.Do(func() { first = true; close(l.stalled) })
		if first {
			<-l.release
			defer close(l.answered)
		}
	}
	return l.Ledger.Attempt(dedupeKey, sessionID, intended...)
}

// TestARoleSendForwardsWhenTheDeliveryLedgerIsSlowAndRecordsTheLateAnswer: the ledger does not answer the send's
// attempt for a while. The send forwards without it and logs so, and the attempt that comes after records the forward.
func TestARoleSendForwardsWhenTheDeliveryLedgerIsSlowAndRecordsTheLateAnswer(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.idle(rig.cfg(), freedRole)
	key := "slow-ledger-" + id.New()
	pair := contracts.CallerKeyPrefix + key
	underlying := rig.harness.config.ledger
	slow := &stalledLedger{Ledger: underlying, key: pair, sessionID: freedNext, stalled: make(chan struct{}), release: make(chan struct{}), answered: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-slow.release:
		default:
			close(slow.release)
		}
	})
	rig.harness.config.ledger = slow
	sent := rig.publishUnder(freedRole, key, "a notice while the ledger is slow")
	testwait.Receive(t, "UNKNOWN: the send to ask the ledger", slow.stalled)
	requireForwardedTo(t, "the send while the ledger is slow", sent, freedNext)
	crashAwaitEvents(t, next, []string{sent.EventID}, nil, "the holder, while the ledger is slow")
	requireLedgerLine(t, rig, "did not answer")
	close(slow.release)
	testwait.Receive(t, "the ledger to give the send its late answer", slow.answered)
	testwait.Eventually(t, "the late attempt to record the forward", func() bool {
		attempt, err := underlying.Attempt(pair, freedNext)
		if err == nil && attempt.Verdict == dedupe.Proceed {
			_ = underlying.Clear(attempt)
		}
		return err == nil && attempt.Verdict == dedupe.Delivered && len(attempt.Forwards) == 1
	})
}
