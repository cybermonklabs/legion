package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
				requireSourceRuleCount(t, rig.harness, native.ForgedSourceReason, "dispatch", 0)
				requireSourceRuleCount(t, rig.harness, topicMismatchReason, "dispatch", 0)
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
	item := passEnvelope(passRole, "dispatch", passSender, "impostor-"+id.New(), "not from Dispatch")
	rig.route(t, rig.token, item, nil).require(t, "the session's own publish", http.StatusBadRequest)
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "the session's hand-over", http.StatusBadRequest)
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the lane holds %+v, want nothing", copies)
	}
}

func TestDispatchsHandOverThatFitsOnlyWithoutItsOriginIsRefused(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("held %t", held), func(t *testing.T) {
			t.Parallel()
			subject, taken := bus.KeptRoleSubject(passRole), http.StatusAccepted
			if held {
				subject, taken = contracts.LegacyAgentSubject(passHolder), http.StatusOK
			}
			item := passEvent(passRole)
			item.Payload = sizedPayload(4096)
			sent := func(on bool, what string, status int, options ...bus.ConnectOption) *passRig {
				rig := newSourceRulePassRig(t, on, options...)
				if held {
					rig.claimed(t, passHolder, passRole, "INFRA")
				}
				rig.send(t, passOf(t, passDispatch(), item)).require(t, what, status)
				return rig
			}
			raw := rawCopy(t, sent(true, "the hand-over with no cap", taken).harness.client, subject, item.EventID)
			raw.Header.Del(bus.KeptKeyedHeader)
			short := bus.WithMaxPayloadCap(int64(storedBytes(raw.Header, raw.Data) - 1))
			if origin := rawCopy(t, sent(false, "the hand-over with the check off", taken, short).harness.client, subject, item.EventID).Header[originWire]; len(origin) != 0 {
				t.Fatalf("under the cap the copy names the origin %q, want it to fit only without", origin)
			}
			if stored := sent(true, "the hand-over with the check on", http.StatusRequestEntityTooLarge, short).stored(t, subject); len(stored) != 0 {
				t.Fatalf("%s holds %+v, want nothing", subject, stored)
			}
		})
	}
}
