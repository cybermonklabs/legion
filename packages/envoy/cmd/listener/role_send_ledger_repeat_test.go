package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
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

// copiesUnder lists the events stored on session's own subject under the caller's key.
func (rig *crashRig) copiesUnder(sessionID, key string) []string {
	rig.t.Helper()
	var events []string
	for _, stored := range rig.stored(contracts.LegacyAgentSubject(sessionID)) {
		if strings.TrimPrefix(stored.item.DedupeKey, roleForwardDedupePrefix) == key {
			events = append(events, stored.item.EventID)
		}
	}
	return events
}

func requireForwardedTo(t *testing.T, what string, answer keyedRoleAnswer, holder string) {
	t.Helper()
	if answer.status != http.StatusOK || answer.Holder != holder || answer.Kept || answer.Duplicate {
		t.Fatalf("%s answered %d %s; want 200, forwarded to %s, not kept and no duplicate", what, answer.status, answer.raw, holder)
	}
}

// handedOverUnder sends a message under key to the holder of the freed role, which does not read it. The holder gives
// the role back and stops, the next session claims the role, and the hand-over forwards the unread message to it.
func handedOverUnder(t *testing.T, key string) (*crashRig, *sessionStandIn, keyedRoleAnswer) {
	t.Helper()
	rig := newCrashRig(t)
	holder := rig.freedHolds(crashAnswerReceived)
	first := rig.publishUnder(freedRole, key, "a notice under its key")
	requireForwardedTo(t, "the first send under the key", first, freedHolder)
	crashAwaitEvents(t, holder, []string{first.EventID}, nil, "the holder, which does not read it")
	requireStatus(t, rig.givesBack(freedHolder, freedRole, freedProcess), http.StatusOK, "the hand-back")
	rig.freedStops(holder)
	rig.requireHeldBy("", "after the hand-back")
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	crashAwaitEvents(t, next, []string{first.EventID}, nil, "the next holder, handed the message its former holder did not read")
	if copies := rig.copiesUnder(freedNext, key); len(copies) != 1 {
		t.Fatalf("UNKNOWN: after the hand-over the next holder holds %v under the key, want the one copy of %s", copies, first.EventID)
	}
	return rig, next, first
}

// TestARoleSendUnderAKeyThatTheHandOverForwardedToTheNextHolderIsARepeat: a holder ends without reading a message under
// a caller's key, and the hand-over forwards it to the role's next holder. The caller sends the message again under the
// same key. The send is a repeat of the copy the next holder holds, and the next holder holds one copy, not two.
func TestARoleSendUnderAKeyThatTheHandOverForwardedToTheNextHolderIsARepeat(t *testing.T) {
	t.Parallel()
	key := "handed-over-" + id.New()
	rig, next, first := handedOverUnder(t, key)
	again := rig.publishUnder(freedRole, key, "a notice under its key")
	if again.status != http.StatusOK || again.Holder != freedNext || again.Kept || !again.Duplicate || again.EventID != first.EventID {
		t.Errorf("the send again under the key answered %d %s; want 200, a duplicate of %s held by %s", again.status, again.raw, first.EventID, freedNext)
	}
	rig.throughHandover(next, freedNext, freedRole)
	if copies := rig.copiesUnder(freedNext, key); len(copies) != 1 {
		t.Fatalf("the next holder holds %v under the key, want the one copy of %s", copies, first.EventID)
	}
}

// TestARoleSendUnderANewKeyAfterAHandOverReachesTheNextHolder is a control: a send under another key is a new message.
func TestARoleSendUnderANewKeyAfterAHandOverReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	rig, next, _ := handedOverUnder(t, "handed-over-"+id.New())
	other := "new-key-" + id.New()
	fresh := rig.publishUnder(freedRole, other, "a notice under a new key")
	requireForwardedTo(t, "the send under a new key", fresh, freedNext)
	crashAwaitEvents(t, next, []string{fresh.EventID}, nil, "the next holder, sent a message under a new key")
	if copies := rig.copiesUnder(freedNext, other); len(copies) != 1 {
		t.Fatalf("the next holder holds %v under the new key, want the one copy of %s", copies, fresh.EventID)
	}
}

// TestARoleSendUnderAKeyThatTheFormerHolderReadReachesTheNextHolderOnce is a control: the former holder read the
// message, so nothing is handed over, and the next holder never got it. The send again under the key reaches it once.
func TestARoleSendUnderAKeyThatTheFormerHolderReadReachesTheNextHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	key := "read-" + id.New()
	holder := rig.freedHolds(answerDone)
	first := rig.publishUnder(freedRole, key, "a notice under its key")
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
	again := rig.publishUnder(freedRole, key, "a notice under its key")
	requireForwardedTo(t, "the send again under the key, to a holder that never got it", again, freedNext)
	crashAwaitEvents(t, next, []string{again.EventID}, nil, "the next holder, sent the message again under its key")
	rig.throughHandover(next, freedNext, freedRole)
	if copies := rig.copiesUnder(freedNext, key); len(copies) != 1 {
		t.Fatalf("the next holder holds %v under the key, want the one copy of %s", copies, again.EventID)
	}
}

// TestAHandOverAfterARoleSendUnderTheSameKeyGivesTheNextHolderNoSecondCopy: the former holder did not read a message
// under a caller's key. Before the hand-over runs, the caller sends the message again and it reaches the next holder.
// The hand-over then finds the next holder's copy and forwards nothing.
func TestAHandOverAfterARoleSendUnderTheSameKeyGivesTheNextHolderNoSecondCopy(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	key := "sent-first-" + id.New()
	holder := rig.freedHolds(crashAnswerReceived)
	first := rig.publishUnder(freedRole, key, "a notice under its key")
	requireForwardedTo(t, "the first send under the key", first, freedHolder)
	crashAwaitEvents(t, holder, []string{first.EventID}, nil, "the holder, which does not read it")
	requireStatus(t, rig.givesBack(freedHolder, freedRole, freedProcess), http.StatusOK, "the hand-back")
	rig.freedStops(holder)
	var skip atomic.Bool
	skip.Store(true)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(role string) bool { return role == freedRole && skip.Load() }})
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	again := rig.publishUnder(freedRole, key, "a notice under its key")
	requireForwardedTo(t, "the send again under the key, before the hand-over", again, freedNext)
	crashAwaitEvents(t, next, []string{again.EventID}, nil, "the next holder, sent the message again before the hand-over")
	skip.Store(false)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	if kept := rig.kept(freedRole); len(kept) != 1 || kept[0] != first.EventID {
		t.Fatalf("UNKNOWN: role %s's kept lane holds %v, want the copy of the unread %s that the hand-over judges", freedRole, kept, first.EventID)
	}
	rig.throughHandover(next, freedNext, freedRole)
	if copies := rig.copiesUnder(freedNext, key); len(copies) != 1 {
		t.Fatalf("the next holder holds %v under the key, want only the copy of %s that the send stored", copies, again.EventID)
	}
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

// TestARoleSendWaitsWhileAnotherPodForwardsItsMessageToTheHolder: another pod of the machine holds the delivery
// ledger's attempt at the pair of the key and the holder, so its forward may still land. The send forwards nothing
// while that attempt holds, and forwards once the other pod gives its attempt up.
func TestARoleSendWaitsWhileAnotherPodForwardsItsMessageToTheHolder(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.idle(rig.cfg(), freedRole)
	key := "other-pod-" + id.New()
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
	go func() { answered <- rig.publishUnder(freedRole, key, "a notice another pod is forwarding") }()
	testwait.Receive(t, "the send to meet pod A's attempt at the pair", watched.seen)
	if copies := rig.copiesUnder(freedNext, key); len(copies) != 0 {
		t.Fatalf("the send forwarded %v while pod A's attempt held the pair, want nothing", copies)
	}
	if err := podA.Clear(attempt); err != nil {
		t.Fatalf("UNKNOWN: pod A's clear of its attempt: %v", err)
	}
	sent := testwait.Receive(t, "the send to answer once pod A gave its attempt up", answered)
	requireForwardedTo(t, "the send after pod A gave its attempt up", sent, freedNext)
	crashAwaitEvents(t, next, []string{sent.EventID}, nil, "the holder, once pod A gave its attempt up")
	if copies := rig.copiesUnder(freedNext, key); len(copies) != 1 {
		t.Fatalf("the holder holds %v under the key, want the one copy of %s", copies, sent.EventID)
	}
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
	key := "no-ledger-" + id.New()
	sent := rig.publishUnder(freedRole, key, "a notice while the ledger is down")
	requireForwardedTo(t, "the send while the ledger is down", sent, freedNext)
	crashAwaitEvents(t, next, []string{sent.EventID}, nil, "the holder, while the ledger is down")
	for line := range strings.Lines(rig.harness.logs.String()) {
		if strings.Contains(line, `"msg":"`+ledgerUnavailableLine+`"`) && strings.Contains(line, `"operation":"attempt"`) && strings.Contains(line, `"role":"`+freedRole+`"`) {
			return
		}
	}
	t.Fatalf("the send logged no %q for its attempt at role %s:\n%s", ledgerUnavailableLine, freedRole, rig.harness.logs.String())
}
