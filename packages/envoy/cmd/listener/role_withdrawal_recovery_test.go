package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runWithdrawalRecoveryCases(t *testing.T) {
	t.Helper()
	for _, name := range []string{"named_dispatch_recovery_before_kept_drain", "named_dispatch_kept_drain_before_recovery"} {
		t.Run(name, func(t *testing.T) {
			rig := newCrashRig(t)
			const a, b, role, key = "ses_named_original", "ses_named_current", "named-recovery", "named-event"
			rig.gone(a)
			rig.gone(b)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
			production := os.Getenv("WITHDRAWAL_MARK_SOURCE") == "production"
			if production {
				// The production setup hands the role back, which the release route does for the
				// process instance that claimed it.
				if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
					t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
				}
			} else {
				rig.claim(rig.away, a, role)
			}
			first := indexMarkedSend(t, rig, a, role, key)
			if first.Code != http.StatusOK {
				t.Fatalf("initial marked send: %d %s", first.Code, first.Body.String())
			}
			original, err := rig.harness.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(a))
			if err != nil {
				t.Fatal(err)
			}
			var e1 contracts.Envelope
			if err := json.Unmarshal(original.Data, &e1); err != nil {
				t.Fatal(err)
			}
			if production {
				productionPromptWithdrawal(t, rig, a, role, original, e1)
				subject, _ := withdrawalIndexSubject(role, original.Sequence)
				stored, found, err := rig.harness.client.ExactStoredMessage(testwait.Context(t), subject)
				if err != nil || !found {
					t.Fatalf("production prompt withdrawal did not store its fact: found=%t %v", found, err)
				}
				storedAt := rig.cfg().takeoverFaults.frameStoredAt(original.Subject, original.Sequence, original.Time)
				if _, err := decodeWithdrawalFact(stored, e1, role, original.Sequence, storedAt); err != nil {
					t.Fatal(err)
				}
			} else {
				indexFixture(t, rig.harness.client, rig.cfg().takeoverFaults, original, nil)
			}
			release, ok := rig.cfg().roleKeepDrains.hold(testwait.Context(t), role)
			if !ok {
				t.Fatal("hold the kept drain's write order")
			}
			release = sync.OnceFunc(release)
			t.Cleanup(release)
			rig.claim(rig.away, b, role)
			keptAnswer := indexMarkedSend(t, rig, a, role, key)
			if keptAnswer.Code != http.StatusAccepted {
				t.Fatalf("moved marked send: %d %s", keptAnswer.Code, keptAnswer.Body.String())
			}
			kept, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
			if err != nil {
				t.Fatal(err)
			}
			var e2 contracts.Envelope
			if err := json.Unmarshal(kept.Data, &e2); err != nil {
				t.Fatal(err)
			}
			if e1.EventID == e2.EventID || e1.DedupeKey != e2.DedupeKey || e2.KeptAt != nil {
				t.Fatalf("not two envelopes of one named event: original=%+v kept=%+v", e1, e2)
			}
			records, err := rig.cfg().client.TakeoverRecords(testwait.Context(t), role)
			if err != nil || len(records) != 1 {
				t.Fatalf("takeover records: %+v %v", records, err)
			}
			if name == "named_dispatch_kept_drain_before_recovery" {
				release()
				rig.idle(rig.cfg(), role)
			}
			result, err := runTakeoverPass(testwait.Context(t), rig.cfg(), records[0])
			if err != nil || result.record.Record.Next <= original.Sequence {
				t.Fatalf("validated recovery did not advance past the withdrawn original: next=%d original=%d err=%v", result.record.Record.Next, original.Sequence, err)
			}
			if name == "named_dispatch_recovery_before_kept_drain" {
				release()
				rig.idle(rig.cfg(), role)
			}
			copies := rig.stored(contracts.LegacyAgentSubject(b))
			if len(copies) != 1 {
				t.Fatalf("named event stored %d canonical holder copies, want one", len(copies))
			}
			winner := e1
			if name == "named_dispatch_kept_drain_before_recovery" {
				winner = e2
			}
			actual, err := rig.harness.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(b))
			if err != nil {
				t.Fatal(err)
			}
			forward := roleForward{item: winner, sessionID: b}
			if actual.MsgID != forward.msgID(actual.Subject) || copies[0].item.EventID != winner.EventID {
				t.Fatalf("wrong canonical stored winner: %+v want event=%s id=%s", actual, winner.EventID, forward.msgID(actual.Subject))
			}
			stand := rig.relayed(b, answerDone)
			got := framesOf(rig.throughMarker(stand, b), "the named role event")
			if len(got) != 1 || got[0].item.EventID != winner.EventID {
				t.Fatalf("actual consumer received %v, want winner %s exactly once", frameEvents(got), winner.EventID)
			}
			old := rig.relayed(a, answerDone)
			if got := framesOf(rig.throughMarker(old, a), "the named role event"); len(got) != 0 {
				t.Fatalf("withdrawn original was delivered: %v", frameEvents(got))
			}
			awaitAcked(t, rig.consumers, a, original.Sequence)
			cursor, err := rig.cfg().client.ReadKeptRoleCursor(testwait.Context(t), role)
			if err != nil || cursor.Cursor.Kept < kept.Sequence {
				t.Fatalf("kept cursor did not finish the canonical duplicate: %+v %v", cursor, err)
			}
			if strings.Contains(rig.harness.logs.String(), "dead letter") {
				t.Fatal("canonical duplicate produced a false dead letter")
			}
		})
	}
}

// productionPromptWithdrawal has the production writer store e1's withdrawal fact, with no fixture
// write: the role lane forwards another envelope of the same named event to a, under the message
// id e1's frame on a's subject took, so the stream answers it as that frame's duplicate. The
// forward's acknowledgement is lost, so the lane pins the message to a; a hands the role back and
// its session record is deleted. The lane's next attempt finds a with no record and the role's
// claim naming no session, withdraws the frame it met by its index fact (publishPromptWithdrawal)
// and keeps its own envelope for the role's next holder. a then registers again and claims the role
// back, so the ordered cases go on from the state the fixture mode starts in, with the lane's kept
// envelope as the kept lane's one copy of the event.
func productionPromptWithdrawal(t *testing.T, rig *crashRig, a, role string, original bus.StoredMessage, e1 contracts.Envelope) {
	t.Helper()
	lane := e1
	lane.EventID = "evt-" + id.New()
	lane.Topic = contracts.RoleTopicPrefix + role
	lane.DedupeKey = frameForwardKey(e1.DedupeKey)
	forward := roleForward{item: lane, sessionID: a}
	if got := forward.msgID(original.Subject); got != original.MsgID || forward.forwarded().DedupeKey != e1.DedupeKey {
		t.Fatalf("production mark setup: the lane's forward of the named event takes message id %q and key %q, not the original frame's %q and %q",
			got, forward.forwarded().DedupeKey, original.MsgID, e1.DedupeKey)
	}
	reached, proceed := make(chan struct{}), make(chan struct{})
	letProceed := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, lane.PayloadSummary, func() {
		close(reached)
		<-proceed
	})
	if err := rig.lane.Publish(lane.Topic, marshalListenerEnvelope(t, lane)); err != nil {
		t.Fatalf("production mark setup: publish the named event on the role lane: %v", err)
	}
	testwait.Receive(t, "production mark setup: the lane's first forward of the named event", reached)
	releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	deleteSessionRecord(t, rig, a)
	letProceed()
	rig.cfg().roleForwards.settled(t)
	if marks := legacyWithdrawalMarks(t, rig, role, e1.EventID); marks != 0 {
		t.Fatalf("production mark setup: the prompt withdrawal left %d kept-lane marks, want its index fact alone", marks)
	}
	rig.register(rig.away, a, "epoch-2")
	rig.claim(rig.away, a, role)
}
