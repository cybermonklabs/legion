package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

func sourceRuleTakenPayload(t *testing.T, role, origin string) int {
	t.Helper()
	_, url := testnats.Start(t)
	harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, url, false, bus.WithMaxPayloadCap(sizedCap)))
	rig := &sizedRig{harness: harness, cfg: harness.config, writer: setupPublishTestClientOn(t, url)}
	item := listenerTestEnvelope("notifications.role."+role, "forged-pass-"+id.New())
	item.Source, item.SourceSession, item.Payload, item.ControllerDelivery = "dispatch", "", sizedPayload(300), contracts.ControllerDeliveryDeliberate
	stored := rig.store(t, contracts.LegacyAgentSubject("ses_calibration"), item, item.DedupeKey, origin)
	if _, err := relayCopyFrame(sourceRuleContext(t), rig.cfg, role, item, stored.Sequence, takenFrameKeep(stored.Keep, item, stored.Time)); err != nil {
		t.Fatal(err)
	}
	raw := rawCopy(t, rig.harness.client, bus.KeptRoleSubject(role), item.EventID)
	return 300 + sizedCap - storedBytes(raw.Header, raw.Data) + sizedMargin
}

func TestSourceRuleNeverDropsAPublishersOriginToFitItsForward(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[on], func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			client := sourceRuleClient(t, url, on, bus.WithMaxPayloadCap(sizedCap))
			harness := newListenerDeliveryHarnessOn(t, client)
			rig := &sizedRig{harness: harness, cfg: harness.config, writer: setupPublishTestClientOn(t, url)}
			const role, holder = "source-fit", "ses_source_fit"
			const origin = "envoy.roles.v1.send.dispatch.caller"
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			item := listenerTestEnvelope("notifications.role."+role, "dispatch-"+id.New())
			item.Source, item.SourceSession, item.Payload, item.ControllerDelivery = "dispatch", "", sizedPayload(300), contracts.ControllerDeliveryDeliberate
			first := rig.store(t, bus.KeptRoleSubject(role), item, item.DedupeKey, origin)
			if err := drainKeptRole(sourceRuleContext(t), rig.cfg, role, time.Now); err != nil {
				t.Fatal(err)
			}
			raw := rawCopy(t, client, contracts.LegacyAgentSubject(holder), item.EventID)
			item.EventID, item.DedupeKey = id.New(), "dispatch-"+id.New()
			item.Payload = sizedPayload(300 + sizedCap - storedBytes(raw.Header, raw.Data) + 1)
			rig.store(t, bus.KeptRoleSubject(role), item, item.DedupeKey, origin)
			ordinary := listenerTestEnvelope("notifications.role."+role, "ordinary-fit-"+id.New())
			rig.store(t, bus.KeptRoleSubject(role), ordinary, ordinary.DedupeKey, ordinary.Topic)
			if err := drainKeptRole(sourceRuleContext(t), rig.cfg, role, time.Now); err != nil {
				t.Fatal(err)
			}
			copies := storedEnvelopes(t, client, contracts.LegacyAgentSubject(holder))
			want := 3
			if on {
				want = 2
			}
			if len(copies) != want {
				t.Fatalf("rule on %t: %d forwards, want %d (first source sequence %d)", on, len(copies), want, first.Sequence)
			}
			if on {
				if got := len(storedEnvelopes(t, client, bus.KeptExpiredSubject(role))); got != 1 {
					t.Errorf("Dispatch has %d expiry notices, want one", got)
				}
				for _, copy := range copies {
					if copy.item.EventID == item.EventID {
						t.Error("stored the oversized publisher copy")
					}
				}
			} else if header := rawCopy(t, client, contracts.LegacyAgentSubject(holder), item.EventID).Header[originWire]; len(header) != 0 {
				t.Errorf("rule-off oversized forward has origin %q, want none", header)
			}
		})
	}
}

func TestSourceRuleTakeoverKeepsPublisherOriginOrEndsTheCopy(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"relay", "takeover"} {
		for _, on := range []bool{false, true} {
			t.Run(path+map[bool]string{false: "-off", true: "-on"}[on], func(t *testing.T) {
				t.Parallel()
				url := testnats.URL(t)
				harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, url, on, bus.WithMaxPayloadCap(sizedCap)))
				rig := &sizedRig{harness: harness, cfg: harness.config, writer: setupPublishTestClientOn(t, url)}
				const role, previous, successor = "source-sized-takeover", "ses_sized_source_previous", "ses_sized_source_successor"
				const origin = "envoy.roles.v1.send.dispatch.caller"
				relays := &sessionRelays{cfg: rig.cfg, logger: rig.cfg.logger}
				deliveries := 0
				deliver := func(item contracts.Envelope) {
					t.Helper()
					deliveries++
					stored := rig.store(t, contracts.LegacyAgentSubject(previous), item, item.DedupeKey, origin)
					if path == "relay" {
						acker := &countingAcker{}
						header, err := natsgo.DecodeHeadersMsg(stored.HeaderBlock)
						if err != nil {
							t.Fatal(err)
						}
						msg := bus.SessionMessage{
							Subject: stored.Subject, Data: stored.Data, Header: header,
							StreamSeq: stored.Sequence, StoredAt: stored.Time, Delivered: 1, SessionAcker: acker,
						}
						verdict, taken := judgeRelayedFrame(t, relays, previous, msg)
						if verdict.action != framePass || !taken.handled || !taken.ended || acker.acks.Load() != 1 {
							t.Fatalf("relay verdict %+v, taken %+v, acknowledgments %d", verdict, taken, acker.acks.Load())
						}
					} else if deliveries != 2 {
						sourceRulePass(t, rig, false, role, previous, successor)
					}
				}
				first := listenerTestEnvelope("notifications.role."+role, "dispatch-"+id.New())
				first.Source, first.SourceSession, first.Payload, first.ControllerDelivery = "dispatch", "", sizedPayload(300), contracts.ControllerDeliveryDeliberate
				deliver(first)
				raw := rawCopy(t, harness.client, bus.KeptRoleSubject(role), first.EventID)
				large := first
				large.EventID, large.DedupeKey = id.New(), "dispatch-"+id.New()
				large.Payload = sizedPayload(300 + sizedCap - storedBytes(raw.Header, raw.Data) + sizedMargin)
				deliver(large)
				ordinary := first
				ordinary.EventID, ordinary.DedupeKey = id.New(), "dispatch-"+id.New()
				deliver(ordinary)
				copies := storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role))
				want := 3
				if on {
					want = 2
				}
				if len(copies) != want || copiesOf(copies, ordinary.EventID) != 1 {
					t.Fatalf("kept %d copies, want %d including the ordinary copy behind %s", len(copies), want, large.EventID)
				}
				if on {
					if copiesOf(copies, large.EventID) != 0 {
						t.Error("stored a publisher copy without its required origin")
					}
					lines := linesIn(harness.logs.String(), originCopyTooLargeLine, map[string]any{"level": "ERROR", "path": path, "event_id": large.EventID})
					if len(lines) != 1 || lines[0]["error"] == "" {
						t.Errorf("size refusal lines %+v, want one ERROR naming the event and its size", lines)
					}
				} else if got := rawCopy(t, harness.client, bus.KeptRoleSubject(role), large.EventID).Header[originWire]; len(got) != 0 {
					t.Errorf("rule off: oversized copy retains origin %q", got)
				}
				requireSourceRuleCount(t, harness, "forged_source", "dispatch", 0)
			})
		}
	}
}
