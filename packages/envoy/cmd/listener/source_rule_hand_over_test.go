package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func newSourceRulePassRig(t *testing.T, on bool, options ...bus.ConnectOption) *passRig {
	t.Helper()
	return newSourceRulePassRigOn(t, testnats.URL(t), on, options...)
}

func newSourceRulePassRigOn(t *testing.T, url string, on bool, options ...bus.ConnectOption) *passRig {
	t.Helper()
	relay := newRelayRigUnownedOn(t, sourceRuleClient(t, url, on, options...), url, relayPauseFirst, relayPauseMax)
	return newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{relay: relay})
}

func (r *passRig) requireOneFromDispatch(t *testing.T, subject string) {
	t.Helper()
	if stored := r.stored(t, subject); len(stored) != 1 || stored[0].Keep.Origin != passDispatchSends {
		t.Fatalf("%s holds %+v, want one copy from the origin %s", subject, stored, passDispatchSends)
	}
}

func (r *passRig) requireDrained(t *testing.T, cfg listenerDeliveryHandlerConfig) {
	t.Helper()
	if err := drainKeptRole(testwait.Context(t), cfg, passRole, time.Now); err != nil {
		t.Fatalf("drain the role's kept lane: %v", err)
	}
	if head, err := readKeptLaneHead(testwait.Context(t), r.harness.client, keptLane{role: passRole}); err != nil || head.left {
		t.Fatalf("the drain left the lane %+v (%v), want it drained", head, err)
	}
}

func TestEveryReaderTakesDispatchsHandOverWithTheSourceCheckOn(t *testing.T) {
	t.Parallel()
	agent, lane := contracts.LegacyAgentSubject(passHolder), bus.KeptRoleSubject(passRole)
	for _, row := range []struct {
		name string
		run  func(t *testing.T, rig *passRig, item contracts.Envelope)
	}{
		{"forwarded, and sent again", func(t *testing.T, rig *passRig, item contracts.Envelope) {
			holder := startSessionStandIn(t, rig.url, passHolder, answerDone)
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusOK)
			requireFrames(t, holder.collect(t, 1, 10*time.Second), item)
			rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the same send again", item.EventID)
			rig.requireOneFromDispatch(t, agent)
		}},
		{"kept, then drained", func(t *testing.T, rig *passRig, item contracts.Envelope) {
			holder := startSessionStandIn(t, rig.url, passHolder, answerDone)
			rig.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusAccepted)
			rig.requireOneFromDispatch(t, lane)
			rig.claimed(t, passHolder, passRole, "INFRA")
			requireFrames(t, holder.collect(t, 1, 10*time.Second), item)
			rig.requireOneFromDispatch(t, agent)
		}},
		{"drained past the copy that the holder has", func(t *testing.T, rig *passRig, item contracts.Envelope) {
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusOK)
			if _, err := rig.harness.client.PublishStoredAckKeptFor(testwait.Context(t), lane, item, bus.KeptAttemptMsgID(item.DedupeKey, passRole, 1), bus.ForwardKeep(passDispatchSends, bus.Keep{})); err != nil {
				t.Fatalf("keep the message beside its forward: %v", err)
			}
			cfg := *rig.deps.delivery
			cfg.ledger = dedupe.NewMemory(deliveryHandlingLimit + ledgerTakeoverMargin)
			rig.requireDrained(t, cfg)
			rig.requireOneFromDispatch(t, agent)
		}},
		{"taken from the former holder", func(t *testing.T, rig *passRig, item contracts.Envelope) { rig.passesOn(t, item, false) }},
		{"handed to the next holder", func(t *testing.T, rig *passRig, item contracts.Envelope) { rig.passesOn(t, item, true) }},
		{"expired with no holder", func(t *testing.T, rig *passRig, item contracts.Envelope) {
			rig.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusAccepted)
			cfg := *rig.deps.delivery
			cfg.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			sweepOnce(testwait.Context(t), cfg)
			if head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, keptLane{role: passRole}); err != nil || head.left {
				t.Fatalf("the sweep left the lane %+v (%v), want its expired copy ended", head, err)
			}
		}},
		{"read by the durable lane", func(t *testing.T, rig *passRig, item contracts.Envelope) {
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusOK)
			raw := rawCopy(t, rig.harness.client, agent, item.EventID)
			jetStreamDeliveryHandler(rig.harness.config)(testwait.Context(t), &natsgo.Msg{Subject: agent, Data: raw.Data, Header: raw.Header})
		}},
	} {
		for name, made := range map[string]func(string) contracts.Envelope{"a post": passPost, "an event": passEvent} {
			t.Run(row.name+", "+name, func(t *testing.T) {
				t.Parallel()
				rig := newSourceRulePassRig(t, true)
				row.run(t, rig, made(passRole))
				if refused := linesIn(rig.harness.logs.String(), sourceRefusedLine, nil); len(refused) != 0 {
					t.Errorf("a reader refused the message: %v", refused)
				}
			})
		}
	}
}

func (r *passRig) passesOn(t *testing.T, item contracts.Envelope, handover bool) {
	t.Helper()
	r.claimed(t, passHolder, passRole, "INFRA")
	r.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusOK)
	cfg := *r.deps.delivery
	cfg.known = openKnownSessionsOn(t, r.harness.client.Conn, time.Now)
	if handover {
		requireStatus(t, r.deregister(t, passHolder, ""), http.StatusOK, "the end of the former holder")
	}
	requireStatus(t, r.subscribe(t, r.namedToken(passOther, "INFRA"), passOther), http.StatusOK, "the registration of the next holder")
	sourceRuleClaim(t, r.harness, passOther, passRole)
	sourceRulePass(t, &sizedRig{harness: r.harness, cfg: cfg, writer: r.harness.client}, handover, passRole, passHolder, passOther)
	r.requireOneFromDispatch(t, bus.KeptRoleSubject(passRole))
	r.requireDrained(t, cfg)
	r.requireOneFromDispatch(t, contracts.LegacyAgentSubject(passOther))
}

func TestASessionCannotSendAsDispatchWithTheSourceCheckOn(t *testing.T) {
	t.Parallel()
	rig := newSourceRulePassRig(t, true)
	item := passEnvelope(passRole, "dispatch", passSender, bus.PublishDedupePrefix+id.New(), "not from Dispatch")
	for what, send := range map[string]func(t *testing.T) passedAs{
		"the session's own publish": func(t *testing.T) passedAs { return rig.route(t, rig.token, item, nil) },
		"the session's hand-over":   func(t *testing.T) passedAs { return rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)) },
	} {
		t.Run(what, func(t *testing.T) {
			answer := send(t).require(t, what, http.StatusBadRequest)
			var refusal listenerwire.APIError
			if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || !slices.Equal(refusal.Expected, []string{"source"}) {
				t.Fatalf("%s is refused with %s (%v), want a refusal of its source", what, answer.body, err)
			}
		})
	}
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the lane holds %+v, want nothing", copies)
	}
}

func TestDispatchsHandOverLeavesRoomForItsOrigin(t *testing.T) {
	t.Parallel()
	agent, lane := contracts.LegacyAgentSubject(passHolder), bus.KeptRoleSubject(passRole)
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("held %t", held), func(t *testing.T) {
			t.Parallel()
			subject, taken := lane, http.StatusAccepted
			if held {
				subject, taken = agent, http.StatusOK
			}
			fits := passEvent(passRole)
			fits.Payload = sizedPayload(100)
			larger := fits
			larger.Payload = sizedPayload(101)
			send := func(t *testing.T, item contracts.Envelope, options ...bus.ConnectOption) (*passRig, passedAs) {
				t.Helper()
				rig := newSourceRulePassRig(t, true, options...)
				if held {
					rig.claimed(t, passHolder, passRole, "INFRA")
				}
				return rig, rig.send(t, passOf(t, passDispatch(), item))
			}
			var limit int64
			if !t.Run("measured", func(t *testing.T) {
				rig, answer := send(t, fits)
				answer.require(t, "the hand-over", taken)
				raw := rawCopy(t, rig.harness.client, subject, fits.EventID)
				raw.Header.Del(native.HeaderOriginSubject)
				if held {
					raw.Header.Set(bus.ControllerDeliveryEpochHeader, widestEpoch)
				} else {
					raw.Header.Set(natsgo.MsgIdHdr, bus.StoredMsgID(fits))
				}
				limit = int64(storedBytes(raw.Header, raw.Data)) + native.OriginHeaderRoomBytes
			}) {
				return
			}
			t.Run("the room is left", func(t *testing.T) {
				rig, answer := send(t, fits, bus.WithMaxPayloadCap(limit))
				answer.require(t, "the hand-over", taken)
				rig.requireOneFromDispatch(t, subject)
			})
			t.Run("one byte larger", func(t *testing.T) {
				rig, answer := send(t, larger, bus.WithMaxPayloadCap(limit))
				answer.require(t, "the hand-over", http.StatusRequestEntityTooLarge)
				for _, on := range []string{agent, lane} {
					if stored := rig.stored(t, on); len(stored) != 0 {
						t.Errorf("%s holds %+v, want nothing", on, stored)
					}
				}
			})
		})
	}
}

var widestEpoch = strconv.FormatUint(math.MaxUint64, 10)

// setDeliveryEpoch sets session's controller delivery epoch in the rig's authority, which answers
// the listener's epoch reads as the Dispatch store's gate does.
func (r *passRig) setDeliveryEpoch(ctx context.Context, session string, epoch uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.authority.SetEpoch(session, epoch)
	return nil
}

func TestDispatchsFirstCopyLeavesRoomForItsOriginWhenItsEpochGainsADigit(t *testing.T) {
	t.Parallel()
	agent, lane := contracts.LegacyAgentSubject(passHolder), bus.KeptRoleSubject(passRole)
	item := passEvent(passRole)
	item.Payload = sizedPayload(100)
	send := func(t *testing.T, gains bool, options ...bus.ConnectOption) (*passRig, passedAs) {
		t.Helper()
		rig := newSourceRulePassRig(t, true, options...)
		if gains {
			publish := rig.deps.delivery.publishAutomaticEnvelope
			rig.deps.delivery.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				if err := rig.setDeliveryEpoch(ctx, session, 10); err != nil {
					return bus.StoredAck{}, err
				}
				return publish(ctx, session, subject, item, msgID, keep)
			}
		}
		rig.claimed(t, passHolder, passRole, "INFRA")
		if err := rig.setDeliveryEpoch(testwait.Context(t), passHolder, 9); err != nil {
			t.Fatalf("set the delivery epoch of %s: %v", passHolder, err)
		}
		return rig, rig.send(t, passOf(t, passDispatch(), item))
	}
	beside := func(t *testing.T, rig *passRig) (*natsgo.RawStreamMsg, int64) {
		t.Helper()
		raw := rawCopy(t, rig.harness.client, agent, item.EventID)
		raw.Header.Del(native.HeaderOriginSubject)
		return raw, int64(storedBytes(raw.Header, raw.Data))
	}
	var oneDigit, widest int64
	if !t.Run("measured at epoch 9", func(t *testing.T) {
		rig, answer := send(t, false)
		answer.require(t, "the hand-over", http.StatusOK)
		raw, size := beside(t, rig)
		if epoch := raw.Header.Get(bus.ControllerDeliveryEpochHeader); epoch != "9" {
			t.Fatalf("the copy was stored at epoch %q, want 9", epoch)
		}
		oneDigit = size + native.OriginHeaderRoomBytes
		raw.Header.Set(bus.ControllerDeliveryEpochHeader, widestEpoch)
		// The stream takes no atomic batches: two headers hold the copy to its permit's seal, and the
		// check counts the widest seal sequence too (bus payload_size.go, underSeal with math.MaxUint64).
		raw.Header.Set(natsgo.ExpectedLastSubjSeqHdr, widestEpoch)
		raw.Header.Set("Nats-Expected-Last-Subject-Sequence-Subject", bus.ControllerDeliveryPermits+"00000000-0000-0000-0000-000000000000")
		widest = int64(storedBytes(raw.Header, raw.Data)) + native.OriginHeaderRoomBytes
	}) {
		return
	}
	t.Run("at the room of a one-digit epoch", func(t *testing.T) {
		rig, answer := send(t, true, bus.WithMaxPayloadCap(oneDigit))
		if answer.status == http.StatusOK {
			raw, size := beside(t, rig)
			t.Errorf("the copy was stored at epoch %s and leaves %d bytes for its origin, want %d",
				raw.Header.Get(bus.ControllerDeliveryEpochHeader), oneDigit-size, native.OriginHeaderRoomBytes)
		}
		answer.require(t, "the hand-over", http.StatusRequestEntityTooLarge)
		for _, on := range []string{agent, lane} {
			if stored := rig.stored(t, on); len(stored) != 0 {
				t.Errorf("%s holds %+v, want nothing", on, stored)
			}
		}
	})
	t.Run("at the room of the widest epoch", func(t *testing.T) {
		rig, answer := send(t, true, bus.WithMaxPayloadCap(widest))
		answer.require(t, "the hand-over", http.StatusOK)
		raw, size := beside(t, rig)
		if epoch := raw.Header.Get(bus.ControllerDeliveryEpochHeader); epoch != "10" || widest-size < native.OriginHeaderRoomBytes {
			t.Fatalf("the copy was stored at epoch %q and leaves %d bytes for its origin, want epoch 10 and %d", epoch, widest-size, native.OriginHeaderRoomBytes)
		}
	})
}

func TestACopyPlantedUnderDispatchsIDIsNoDelivery(t *testing.T) {
	t.Parallel()
	agent, lane := contracts.LegacyAgentSubject(passHolder), bus.KeptRoleSubject(passRole)
	for name, made := range map[string]func(string) contracts.Envelope{"a post": passPost, "an event": passEvent} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s kept for the next holder, source check %t", name, on), func(t *testing.T) {
				t.Parallel()
				rig := newSourceRulePassRig(t, on)
				item := made(passRole)
				rig.plants(t, lane, marshalListenerEnvelope(t, item), bus.KeptAttemptMsgID(item.DedupeKey, passRole, 1))
				rig.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusAccepted)
				if kept := rig.stored(t, lane); !on && len(kept) != 1 {
					t.Fatalf("the lane holds %d copies, want the planted one alone", len(kept))
				}
				rig.claimed(t, passHolder, passRole, "INFRA")
				rig.requireDrained(t, *rig.deps.delivery)
				if on {
					rig.requireOneFromDispatch(t, agent)
				} else if stored := rig.stored(t, agent); len(stored) != 1 {
					t.Fatalf("the holder has %d copies, want one", len(stored))
				}
			})
		}
	}
}

func TestASendToALiveHolderGoesPastAPlantedCopy(t *testing.T) {
	t.Parallel()
	const ofASession, ofADaemon = "a session's message", "a daemon's notice"
	agent := contracts.LegacyAgentSubject(passHolder)
	asAnother := func(t *testing.T, forward contracts.Envelope) []byte {
		if forward.Source == "agent" {
			forward.Source = "github"
		}
		return marshalListenerEnvelope(t, forward)
	}
	forged := plantedCopy{"a forged source", agent, asAnother}
	undecodable := plantedCopy{"no envelope", agent, undecodableCopy}
	elsewhere := plantedCopy{"another subject", contracts.AgentSubject("INFRA", passHolder), marshalListenerEnvelope}
	fromAnAgent := func(t *testing.T, forward contracts.Envelope) []byte {
		forward.Source, forward.SourceSession, forward.PayloadSummary = "agent", passSender, "an agent's words"
		return marshalListenerEnvelope(t, forward)
	}
	another := plantedCopy{"another key", agent, func(t *testing.T, forward contracts.Envelope) []byte {
		forward.DedupeKey += "-other"
		return fromAnAgent(t, forward)
	}}
	sameKey := plantedCopy{"its key from an agent", agent, fromAnAgent}
	fromDispatch := func(made func(string) contracts.Envelope) func(*testing.T) (native.RolePassRequest, contracts.Envelope) {
		return func(t *testing.T) (native.RolePassRequest, contracts.Envelope) {
			item := made(passRole)
			return passOf(t, passDispatch(), item), roleForward{item: item, sessionID: passHolder}.forwarded()
		}
	}
	for sender, made := range map[string]func(*testing.T) (native.RolePassRequest, contracts.Envelope){
		"a post":   fromDispatch(passPost),
		"an event": fromDispatch(passEvent),
		ofASession: func(t *testing.T) (native.RolePassRequest, contracts.Envelope) {
			item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message")
			forward := item
			forward.DedupeKey = callersForwardKey(item)
			return passOf(t, passSession(passSender, "INFRA"), item), forward
		},
		"a daemon's task": func(t *testing.T) (native.RolePassRequest, contracts.Envelope) {
			item := passEnvelope(passRole, "agent", passDaemonSession, "legion-outbox:"+id.New(), "a task")
			forward := item
			forward.DedupeKey = callersForwardKey(item)
			return passOf(t, passDaemon("INFRA"), item), forward
		},
		ofADaemon: func(t *testing.T) (native.RolePassRequest, contracts.Envelope) {
			item := passEnvelope(passRole, "agent", passDaemonSession, "legion-notice:"+id.New(), "a notice")
			forward := item
			forward.DedupeKey = callersForwardKey(item)
			return passOf(t, passDaemon("INFRA"), item), forward
		},
	} {
		planted := []plantedCopy{forged, undecodable, another, elsewhere}
		if sender != ofASession && sender != ofADaemon {
			planted = append([]plantedCopy{sameKey}, planted...)
		}
		t.Run(sender, func(t *testing.T) {
			t.Parallel()
			rig := newSourceRulePassRig(t, true)
			rig.claimed(t, passHolder, passRole, "INFRA")
			request, forward := made(t)
			first := bus.KeyedMsgID(forward, agent)
			msgID := first
			for _, copy := range planted {
				msgID = pastOtherMsgID(first, rig.plants(t, copy.subject, copy.data(t, forward), msgID))
			}
			eventID := ""
			for range 2 {
				answer := rig.send(t, request).require(t, "the send", http.StatusOK)
				if eventID == "" {
					eventID = answer.taken.EventID
				} else if answer.taken.EventID != eventID {
					t.Errorf("the repeat hears of the event %s, want %s, which the first send stored", answer.taken.EventID, eventID)
				}
				var own []bus.StoredMessage
				for _, stored := range rig.stored(t, agent) {
					if stored.Keep.Origin != agent {
						own = append(own, stored)
					}
				}
				if len(own) != 1 || own[0].MsgID != msgID {
					t.Fatalf("the holder has %+v, want one copy under %s", own, msgID)
				}
				rig.deps.confirmed = newConfirmedRecord(t)
			}
		})
	}
	for _, row := range []struct {
		planted plantedCopy
		stands  bool
	}{{forged, true}, {elsewhere, false}, {undecodable, false}} {
		t.Run("an event behind "+row.planted.name+", with the source check off", func(t *testing.T) {
			t.Parallel()
			rig := newSourceRulePassRig(t, false)
			rig.claimed(t, passHolder, passRole, "INFRA")
			request, forward := fromDispatch(passEvent)(t)
			rig.plants(t, row.planted.subject, row.planted.data(t, forward), bus.KeyedMsgID(forward, agent))
			before := len(rig.stored(t, agent))
			if answer := rig.send(t, request); row.stands {
				answer.require(t, "the send", http.StatusOK)
			} else {
				answer.requireCode(t, "the send", listenerwire.CodeMaybeStored)
			}
			if stored := rig.stored(t, agent); len(stored) != before {
				t.Fatalf("the holder has %d copies, want %d: nothing new", len(stored), before)
			}
		})
	}
	t.Run("a session's message past a planted copy that stands behind a withdrawn one", func(t *testing.T) {
		t.Parallel()
		rig := newSourceRulePassRig(t, true)
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message")
		forward := item
		forward.DedupeKey = callersForwardKey(item)
		first := bus.KeyedMsgID(forward, agent)
		withdrawn := plantWithdrawn(t, rig.harness.client, passRole, passHolder, forward, first, bus.KeptReceipt{})
		planted := rig.plants(t, agent, asAnother(t, forward), withdrawnForwardMsgID(first, withdrawn))
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "the send", http.StatusOK)
		if stored := rig.stored(t, agent); len(stored) != 3 || stored[2].MsgID != pastOtherMsgID(first, planted) {
			t.Fatalf("the holder has %+v, want the message once more, under the id that the drain gives it", stored)
		}
	})
	t.Run("a daemon's message owes its receipt under the id past the planted copy", func(t *testing.T) {
		t.Parallel()
		rig := newSourceRulePassRig(t, true)
		rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
		rig.claimed(t, passHolder, passRole, "INFRA")
		item := passEnvelope(passRole, "agent", "", "legion-outbox:"+id.New(), "the daemon's task")
		forward := item
		forward.DedupeKey = callersForwardKey(item)
		first := bus.KeyedMsgID(forward, agent)
		msgID := pastOtherMsgID(first, rig.plants(t, agent, asAnother(t, forward), first))
		rig.route(t, "daemon", item, nil).require(t, "the daemon's task on its own route", http.StatusOK)
		stored := rig.stored(t, agent)
		if len(stored) != 2 || stored[1].MsgID != msgID || stored[1].Keep.Receipt.ID != receiptKeyPrefix+passRole+"."+msgID {
			t.Fatalf("the holder has %+v, want the task under %s, with a receipt of that id", stored, msgID)
		}
	})
	t.Run("a session's message behind another session's under the same key", func(t *testing.T) {
		t.Parallel()
		rig := newSourceRulePassRig(t, true)
		rig.claimed(t, passHolder, passRole, "INFRA")
		const words = "the other session's words"
		item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message")
		forward := item
		forward.DedupeKey, forward.SourceSession, forward.PayloadSummary = callersForwardKey(item), "ses_pass_other_sender", words
		rig.plants(t, agent, marshalListenerEnvelope(t, forward), bus.KeyedMsgID(forward, agent))
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).requireKeyTaken(t, "the send", words)
		if stored := rig.stored(t, agent); len(stored) != 1 {
			t.Fatalf("the holder has %d copies, want the other session's alone", len(stored))
		}
	})
}

func TestALateFrameWhoseSourceIsRefusedPutsNoCopyOnAKeptLane(t *testing.T) {
	t.Parallel()
	rig := newSourceRulePassRig(t, true)
	rig.claimed(t, passHolder, passRole, "INFRA")
	agent := contracts.LegacyAgentSubject(passHolder)
	item := passEvent(passRole)
	forward := roleForward{item: item, sessionID: passHolder}
	first := forward.msgID(agent)
	_, late := plantLateFrame(t, rig.harness.client, passHolder, forward.forwarded(), first,
		bus.Keep{For: time.Hour, Since: time.Now().Add(-2 * lateFrameAge)})
	for try := range 3 {
		rig.send(t, passOf(t, passDispatch(), item)).require(t, "the send", http.StatusOK)
		for _, lane := range []string{bus.KeptRoleSubject(passRole), bus.KeptRoleForSubject(time.Hour, passRole)} {
			if kept := rig.stored(t, lane); len(kept) != 0 {
				t.Fatalf("after try %d %s holds %d copies, want none of a frame whose source is refused", try, lane, len(kept))
			}
		}
		if stored := rig.stored(t, agent); len(stored) != 2 || stored[1].MsgID != pastOtherMsgID(first, late) {
			t.Fatalf("after try %d the holder has %+v, want the message once past the late frame", try, stored)
		}
		rig.deps.confirmed = newConfirmedRecord(t)
	}
}

func TestARepeatOfDispatchsKnowsTheCopyThatTheDrainHandedOver(t *testing.T) {
	t.Parallel()
	for name, made := range map[string]func(string) contracts.Envelope{"a post": passPost, "an event": passEvent} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSourceRulePassRig(t, true)
			request := passOf(t, passDispatch(), made(passRole))
			rig.send(t, request).require(t, "the hand-over with no holder", http.StatusAccepted)
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.requireDrained(t, *rig.deps.delivery)
			rig.send(t, request).require(t, "the repeat, to the holder", http.StatusOK)
			rig.requireOneFromDispatch(t, contracts.LegacyAgentSubject(passHolder))
		})
	}
}

func TestASendWaitsForACopyThatCannotBeReadNow(t *testing.T) {
	t.Parallel()
	agent := contracts.LegacyAgentSubject(passHolder)
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	rig := newSourceRulePassRigOn(t, reads.URL(), true)
	rig.claimed(t, passHolder, passRole, "INFRA")
	item := passEvent(passRole)
	request, forward := passOf(t, passDispatch(), item), roleForward{item: item, sessionID: passHolder}
	planted := rig.plants(t, agent, marshalListenerEnvelope(t, forward.forwarded()), forward.msgID(agent))
	reads.Damage(agent, planted)
	reads.Fail(bustest.LastRead, agent, -1)
	rig.send(t, request).requireCode(t, "the send while the copy under its id cannot be read", listenerwire.CodeMaybeStored)
	reads.Heal()
	if stored := rig.stored(t, agent); len(stored) != 1 {
		t.Fatalf("the holder has %d copies, want the unread one alone", len(stored))
	}
	rig.send(t, request).require(t, "the send once the copy is read as planted", http.StatusOK)
	if stored := rig.stored(t, agent); len(stored) != 2 || stored[1].Keep.Origin != passDispatchSends {
		t.Fatalf("the holder has %+v, want Dispatch's copy behind the planted one", stored)
	}
}

func TestASendPastAPlantedCopyFollowsItsRoleToTheNextHolder(t *testing.T) {
	t.Parallel()
	const next = "ses_pass_next_holder"
	agent, nextAgent := contracts.LegacyAgentSubject(passHolder), contracts.LegacyAgentSubject(next)
	rig := newSourceRulePassRig(t, true)
	rig.claimed(t, passHolder, passRole, "INFRA")
	item := passEvent(passRole)
	first := roleForward{item: item, sessionID: passHolder}
	rig.plants(t, agent, marshalListenerEnvelope(t, first.forwarded()), first.msgID(agent))

	delivery := *rig.deps.delivery
	forward := delivery.forwardRole
	var moves sync.Once
	delivery.forwardRole = func(ctx context.Context, subject string, sent contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, sent, msgID, timeout, keep)
		if err != nil {
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			moves.Do(func() { rig.claimed(t, next, passRole, "INFRA") })
			return ack, err
		}, nil
	}
	rig.deps.delivery = &delivery
	for _, what := range []string{"the send", "its repeat on another listener"} {
		rig.send(t, passOf(t, passDispatch(), item)).require(t, what, http.StatusOK)
		rig.deps.confirmed = newConfirmedRecord(t)
	}
	if stored := rig.stored(t, nextAgent); len(stored) != 1 || stored[0].MsgID != (roleForward{item: item, sessionID: next}).msgID(nextAgent) {
		t.Fatalf("the next holder has %+v, want one copy, under its own id", stored)
	}
	if stored := rig.stored(t, agent); len(stored) != 1 {
		t.Fatalf("the former holder has %d copies, want the planted one alone", len(stored))
	}
}

func TestAKeptMessagePassesAnAgentsCopyUnderItsOwnKey(t *testing.T) {
	t.Parallel()
	agent, lane := contracts.LegacyAgentSubject(passHolder), bus.KeptRoleSubject(passRole)
	byTheRoleService := func(t *testing.T, rig *passRig, item contracts.Envelope) passedAs {
		return rig.send(t, passOf(t, passDispatch(), item))
	}
	for name, row := range map[string]struct {
		item contracts.Envelope
		keep func(t *testing.T, rig *passRig, item contracts.Envelope) passedAs
	}{
		"a post":   {passPost(passRole), byTheRoleService},
		"an event": {passEvent(passRole), byTheRoleService},
		"a daemon's task": {passEnvelope(passRole, "agent", passDaemonSession, "legion-outbox:"+id.New(), "a task"), func(t *testing.T, rig *passRig, item contracts.Envelope) passedAs {
			rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
			return rig.route(t, "daemon", item, nil)
		}},
	} {
		for _, planted := range []struct {
			place, subject string
			otherKeys      []string
		}{
			{"on the holder's subject", agent, []string{""}},
			{"on the lane", lane, []string{""}},
			{"on the lane, under another key", lane, []string{"-other"}},
			{"twice on the lane", lane, []string{"", "-other"}},
		} {
			for _, on := range []bool{true, false} {
				if !on && name != "an event" {
					continue
				}
				t.Run(fmt.Sprintf("%s, planted %s, source check %t", name, planted.place, on), func(t *testing.T) {
					t.Parallel()
					rig := newSourceRulePassRig(t, on)
					rig.claimed(t, passHolder, passRole, "INFRA")
					rig.goesSilent()
					forward := row.item
					forward.DedupeKey = roleForwardDedupePrefix + row.item.DedupeKey
					msgID := bus.KeyedMsgID(forward, agent)
					identity := keptRoleIdentity(passRole, row.item)
					for _, otherKey := range planted.otherKeys {
						copied, id := forward, msgID
						if planted.subject == lane {
							copied, id = row.item, identity.LogicalID()
							copied.DedupeKey += otherKey
						}
						copied.Source, copied.SourceSession, copied.PayloadSummary = "agent", passSender, "an agent's words"
						identity.After = rig.plants(t, planted.subject, marshalListenerEnvelope(t, copied), id)
					}
					if planted.subject == agent {
						msgID = pastOtherMsgID(msgID, identity.After)
					}
					answer := row.keep(t, rig, row.item)
					if on {
						answer.require(t, "the message for a silent holder", http.StatusAccepted)
					}
					awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
					rig.comesBack(t)
					rig.requireDrained(t, *rig.deps.delivery)
					var got contracts.Envelope
					stored := rig.stored(t, agent)
					if !on {
						if len(stored) != len(planted.otherKeys) {
							t.Fatalf("the holder has %+v, want what was planted alone", stored)
						}
						return
					}
					last := len(planted.otherKeys)
					if len(stored) != last+1 || stored[last].MsgID != msgID {
						t.Fatalf("the holder has %+v, want the kept message behind what was planted, under %s", stored, msgID)
					}
					if err := json.Unmarshal(stored[last].Data, &got); err != nil || got.PayloadSummary != row.item.PayloadSummary {
						t.Fatalf("the holder was sent %+v (%v), want the kept message's own words", got, err)
					}
				})
			}
		}
	}
}
