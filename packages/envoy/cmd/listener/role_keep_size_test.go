package main

import (
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	copyEndCap    = 8 << 10
	copyEndSender = "ses_copy_end_sender"
	copyEndHolder = "ses_copy_end_holder"
)

var copyEndLive = session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}

type copyEndRig struct {
	harness listenerDeliveryHarness
	cfg     listenerDeliveryHandlerConfig
	writer  *bus.Client
	url     string
}

func newCopyEndRig(t *testing.T) *copyEndRig {
	t.Helper()
	url := testnats.URL(t)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url, bus.WithMaxPayloadCap(copyEndCap)))
	return &copyEndRig{harness: harness, cfg: wireTestRoleForwarder(t, harness.config), writer: setupPublishTestClientOn(t, url), url: url}
}

func (r *copyEndRig) count(t *testing.T, series string) int64 {
	t.Helper()
	return max(0, counterValue(t, metricsBody(t, r.harness), series))
}

func (r *copyEndRig) store(t *testing.T, subject string, item contracts.Envelope, msgID string, keep bus.Keep) uint64 {
	t.Helper()
	ack, err := r.writer.PublishStoredAckKeptFor(testwait.Context(t), subject, item, msgID, keep)
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.PayloadSummary, subject, err)
	}
	return ack.Sequence
}

func (r *copyEndRig) deliver(t *testing.T, topic string, item contracts.Envelope) {
	t.Helper()
	coreNATSDeliveryHandler(r.cfg)(&natsgo.Msg{Subject: topic, Data: marshalListenerEnvelope(t, item)})
	r.cfg.roleForwards.settled(t)
}

func (r *copyEndRig) nextSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := r.writer.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.LastSeq + 1
}

func copyEndBytes(header natsgo.Header, body []byte) int {
	return bus.MessageBytes(&natsgo.Msg{Header: header, Data: body})
}

func copyEndSized(t *testing.T, item contracts.Envelope, size int, bytesOf func(contracts.Envelope) int) contracts.Envelope {
	t.Helper()
	item.Payload = "x"
	fixed := bytesOf(item) - 1
	if size <= fixed {
		t.Fatalf("UNKNOWN: a copy of %d bytes is no larger than its fixed fields, %d bytes", size, fixed)
	}
	item.Payload = strings.Repeat("x", size-fixed)
	if got := bytesOf(item); got != size {
		t.Fatalf("UNKNOWN: the padded copy takes %d bytes, want %d", got, size)
	}
	return item
}

type copyEndInput struct {
	name        string
	over        int
	pastWithout bool
	reason      string
}

var copyEndInputs = []copyEndInput{
	{name: "at the max with its origin header", over: 0},
	{name: "one byte past the max only for its origin header", over: 1, reason: "origin_too_large"},
	{name: "one byte past the max without its origin header", pastWithout: true, reason: "too_large"},
}

var copyEndPastInputs = copyEndInputs[1:]

func (in copyEndInput) size(t *testing.T, item contracts.Envelope, withOrigin, withoutOrigin func(contracts.Envelope) int) contracts.Envelope {
	t.Helper()
	return in.sizeTo(t, copyEndCap, item, withOrigin, withoutOrigin)
}

func (in copyEndInput) sizeTo(t *testing.T, limit int, item contracts.Envelope, withOrigin, withoutOrigin func(contracts.Envelope) int) contracts.Envelope {
	t.Helper()
	if in.pastWithout {
		return copyEndSized(t, item, limit+1, withoutOrigin)
	}
	return copyEndSized(t, item, limit+in.over, withOrigin)
}

func originHeader(header natsgo.Header, origin string) natsgo.Header {
	header.Set(originWire, origin)
	return header
}

func deadLettersSeries(reason string) string {
	return fmt.Sprintf(`test_role_dead_letters{result="stored",reason=%q}`, reason)
}

func (r *copyEndRig) requireDeadLetter(t *testing.T, what string, sender string, input contracts.Envelope, reason string) {
	t.Helper()
	letters := sentTo(t, r.harness.client, sender)
	if len(letters) != 1 || letters[0].Source != "envoy" || letters[0].SourceEventID != input.EventID ||
		!strings.HasPrefix(letters[0].DedupeKey, deadLetterKeyPrefix) {
		t.Fatalf("%s: the sender's subject holds %+v, want one dead letter for %s", what, letters, input.EventID)
	}
	if got := r.count(t, deadLettersSeries(reason)); got != 1 {
		t.Fatalf("%s: %s counts %d, want 1; metrics:\n%s", what, deadLettersSeries(reason), got, metricsBody(t, r.harness))
	}
}

func (r *copyEndRig) requireEnd(t *testing.T, what string, sender string, input contracts.Envelope, in copyEndInput) {
	t.Helper()
	if in.reason != "" {
		r.requireDeadLetter(t, what, sender, input, in.reason)
		return
	}
	if letters := sentTo(t, r.harness.client, sender); len(letters) != 0 {
		t.Fatalf("%s: the sender of a copy at the max got %+v, want nothing", what, letters)
	}
}

func (r *copyEndRig) requireSuperseded(t *testing.T, what string, sender string, input contracts.Envelope, reason string) {
	t.Helper()
	if letters := sentTo(t, r.harness.client, sender); len(letters) != 0 {
		t.Fatalf("%s: the sender's subject holds %+v, want no dead letter while the holder gets the message", what, letters)
	}
	series := `test_role_kept_copy_superseded{reason="` + reason + `"}`
	if got := r.count(t, series); got != 1 {
		t.Fatalf("%s: %s counts %d, want 1; metrics:\n%s", what, series, got, metricsBody(t, r.harness))
	}
	lines := linesIn(r.harness.logs.String(), roleKeptCopySupersededLine, map[string]any{"level": "WARN", "event_id": input.EventID, "source_session": sender, "reason": reason})
	if len(lines) != 1 {
		t.Fatalf("%s: the log holds %d WARN lines of the superseded copy under reason %s, want 1:\n%s", what, len(lines), reason, r.harness.logs.String())
	}
}

func requireNoHolderNotice(t *testing.T, client *bus.Client, what, subject string) {
	t.Helper()
	for _, stored := range storedEnvelopes(t, client, subject) {
		if stored.item.Source == "envoy" {
			t.Fatalf("%s: %s holds Envoy's message %+v, want none", what, subject, stored.item)
		}
	}
}

func eventsOf(stored []storedEnvelope) []string {
	ids := make([]string, 0, len(stored))
	for _, s := range stored {
		ids = append(ids, s.item.EventID)
	}
	return ids
}

func TestACopyThatTheOriginHeaderPushesPastTheMaxIsDeadLetteredToItsSender(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"forward to a live holder", "keep for a role with no holder"} {
		forward := path == "forward to a live holder"
		for _, input := range copyEndInputs {
			t.Run(path+"/"+input.name, func(t *testing.T) {
				t.Parallel()
				rig := newCopyEndRig(t)
				const role = "copy-end-band"
				topic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(copyEndHolder)
				var epoch uint64
				if forward {
					claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
					var err error
					if _, epoch, err = readRoleClaimHolder(testwait.Context(t), rig.cfg, role); err != nil {
						t.Fatal(err)
					}
				}
				stored := func(withOrigin bool) func(contracts.Envelope) int {
					return func(item contracts.Envelope) int {
						header, body := natsgo.Header{}, marshalListenerEnvelope(t, item)
						if forward {
							handed := roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
							header.Set(natsgo.MsgIdHdr, handed.msgID(agent))
							body = marshalListenerEnvelope(t, handed.forwarded())
						} else {
							header.Set(natsgo.MsgIdHdr, bus.KeptMsgID(bus.MsgIDKey(item).String(), role))
						}
						if withOrigin {
							originHeader(header, topic)
						}
						return copyEndBytes(header, body)
					}
				}
				in := input.size(t, listenerCopy(role, copyEndSender, "the input"), stored(true), stored(false))
				rig.deliver(t, topic, in)
				next := listenerCopy(role, copyEndSender, "the next copy")
				rig.deliver(t, topic, next)
				awaitKeptHandoversIdle(t, &rig.cfg, role)

				arrived := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role))
				if forward {
					arrived = storedEnvelopes(t, rig.harness.client, agent)
				}
				events := eventsOf(arrived)
				if input.reason == "" {
					if len(arrived) != 2 || arrived[0].item.EventID != in.EventID || arrived[0].item.Payload != in.Payload || arrived[1].item.EventID != next.EventID {
						t.Fatalf("the input whose copy takes exactly the max reached %v, want it whole and then the next copy", events)
					}
					if letters := sentTo(t, rig.harness.client, copyEndSender); len(letters) != 0 {
						t.Fatalf("the sender of a copy that fits got %+v, want nothing", letters)
					}
					return
				}
				if len(arrived) != 1 || arrived[0].item.EventID != next.EventID || arrived[0].item.PayloadSummary != next.PayloadSummary {
					t.Fatalf("the %s of the input past the max and the next copy reached %v, want the next copy alone, whole", path, events)
				}
				rig.requireDeadLetter(t, path, copyEndSender, in, input.reason)
				requireNoHolderNotice(t, rig.harness.client, path, agent)
				requireNoHolderNotice(t, rig.harness.client, path, bus.KeptRoleSubject(role))
			})
		}
	}
}
