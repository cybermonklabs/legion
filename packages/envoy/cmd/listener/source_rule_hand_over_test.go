package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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
	url := testnats.URL(t)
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
			cfg.dedupeCache, cfg.attemptCache = dedupe.New[bus.MsgKey](time.Minute), dedupe.New[bus.MsgKey](time.Minute)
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

func (r *passRig) setDeliveryEpoch(ctx context.Context, session string, epoch int64) error {
	_, err := r.deliveries.Pool.Exec(ctx, `
		insert into public.controller_delivery_epochs as epochs (session_id, epoch) values ($1, $2)
		on conflict (session_id) do update set epoch = excluded.epoch
	`, session, epoch)
	return err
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
			t.Run(fmt.Sprintf("%s to a live holder, source check %t", name, on), func(t *testing.T) {
				t.Parallel()
				rig := newSourceRulePassRig(t, on)
				rig.claimed(t, passHolder, passRole, "INFRA")
				item := made(passRole)
				forward := roleForward{item: item, sessionID: passHolder}
				rig.plants(t, agent, marshalListenerEnvelope(t, forward.forwarded()), forward.msgID(agent))
				answer := rig.send(t, passOf(t, passDispatch(), item))
				if !on {
					answer.require(t, "the hand-over", http.StatusOK)
					return
				}
				answer.requireCode(t, "the hand-over", listenerwire.CodeMaybeStored)
			})
			t.Run(fmt.Sprintf("%s kept for the next holder, source check %t", name, on), func(t *testing.T) {
				t.Parallel()
				rig := newSourceRulePassRig(t, on)
				item := made(passRole)
				rig.plants(t, lane, marshalListenerEnvelope(t, item), bus.KeptAttemptMsgID(item.DedupeKey, passRole, 1))
				rig.send(t, passOf(t, passDispatch(), item)).require(t, "the hand-over", http.StatusAccepted)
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
