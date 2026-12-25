package main

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

func dispatchCopy(role, summary string) contracts.Envelope {
	item := listenerCopy(role, "", summary)
	item.Source, item.DedupeKey, item.SourceEventID = "dispatch", "dispatch-"+id.New(), "4242"
	return item
}

func unansweredCopy(role, summary string) contracts.Envelope {
	item := listenerCopy(role, "", summary)
	item.Source = "dispatch"
	return item
}

// TestACopyThatDispatchAnswersForEndsThroughItsNoticeOnlyWhereAKeptLaneHoldsIt holds the one end's
// other two sender kinds: a Dispatch role copy that a kept lane holds ends through Dispatch's expiry
// notice, which Dispatch's reader judges as it judges any expiry notice; every other Dispatch copy
// ends in the ERROR line under dispatch_no_notice, and a copy that answers to no one in the
// unaccounted ERROR line. None gets a dead letter.
func TestACopyThatDispatchAnswersForEndsThroughItsNoticeOnlyWhereAKeptLaneHoldsIt(t *testing.T) {
	t.Parallel()
	for _, in := range copyEndPastInputs {
		t.Run("the drain of an outbox copy/"+in.name, func(t *testing.T) {
			t.Parallel()
			const role = "copy-end-notice"
			rig, input, _ := copyEndDrain(t, in, dispatchCopy(role, "the input"), bus.KeptRoleSubject(role), bus.Keep{})
			requireExpiryNotice(t, rig, role, in.reason, input, false)
		})
		t.Run("the drain of a copy kept for a time Dispatch asked/"+in.name, func(t *testing.T) {
			t.Parallel()
			const role = "copy-end-notice-kept"
			keep := bus.KeepFor(2*time.Hour, "dispatch-keep-"+id.New())
			rig, input, _ := copyEndDrain(t, in, dispatchCopy(role, "the input"), bus.KeptRoleForSubject(2*time.Hour, role), keep)
			requireExpiryNotice(t, rig, role, in.reason, input, true)
		})
		t.Run("the drain of a copy that answers to no one/"+in.name, func(t *testing.T) {
			t.Parallel()
			const role = "copy-end-unanswered-drain"
			rig, input, _ := copyEndDrain(t, in, unansweredCopy(role, "the input"), bus.KeptRoleSubject(role), bus.Keep{})
			requireUnaccounted(t, rig, in.reason, "no_sender", input)
		})
		for _, kind := range []string{"dispatch", "unanswered"} {
			untold := "dispatch_no_notice"
			copyOf := dispatchCopy
			if kind == "unanswered" {
				untold, copyOf = "no_sender", unansweredCopy
			}
			t.Run(fmt.Sprintf("the role lane's keep of a %s copy/%s", kind, in.name), func(t *testing.T) {
				t.Parallel()
				rig := newCopyEndRig(t)
				const role = "copy-end-kinds-keep"
				topic := contracts.RoleTopicPrefix + role
				kept := func(withOrigin bool) func(contracts.Envelope) int {
					return func(item contracts.Envelope) int {
						header := natsgo.Header{natsgo.MsgIdHdr: {bus.KeptMsgID(bus.MsgIDKey(item).String(), role)}}
						if withOrigin {
							originHeader(header, topic)
						}
						return copyEndBytes(header, marshalListenerEnvelope(t, item))
					}
				}
				input := in.size(t, copyOf(role, "the input"), kept(true), kept(false))
				rig.deliver(t, topic, input)
				awaitKeptHandoversIdle(t, &rig.cfg, role)
				requireUnaccounted(t, rig, in.reason, untold, input)
			})
		}
		t.Run("the role lane's forward of a Dispatch copy/"+in.name, func(t *testing.T) {
			t.Parallel()
			rig := newCopyEndRig(t)
			const role = "copy-end-kinds-forward"
			topic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(copyEndHolder)
			claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
			_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.cfg, role)
			if err != nil {
				t.Fatal(err)
			}
			forwarded := func(withOrigin bool) func(contracts.Envelope) int {
				return func(item contracts.Envelope) int {
					handed := roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
					header := natsgo.Header{natsgo.MsgIdHdr: {handed.msgID(agent)}}
					if withOrigin {
						originHeader(header, topic)
					}
					return copyEndBytes(header, marshalListenerEnvelope(t, handed.forwarded()))
				}
			}
			input := in.size(t, dispatchCopy(role, "the input"), forwarded(true), forwarded(false))
			rig.deliver(t, topic, input)
			requireUnaccounted(t, rig, in.reason, "dispatch_no_notice", input)
			requireNoHolderNotice(t, rig.harness.client, "the forward", agent)
		})
		t.Run("the takeover pass's copy of a Dispatch copy/"+in.name, func(t *testing.T) {
			t.Parallel()
			taken := newCopyEndTaken(t, in, dispatchCopy("copy-end-kinds-taken", "the input"), true, false)
			taken.pass(t)
			taken.requireNextKeptAlone(t)
			requireUnaccounted(t, taken.rig, in.reason, "dispatch_no_notice", taken.input)
		})
		t.Run("the hand-over of a direct Dispatch copy/"+in.name, func(t *testing.T) {
			t.Parallel()
			input := listenerTestEnvelope("", "dispatch-"+id.New())
			input.Source, input.SourceEventID = "dispatch", "4242"
			rig, input, _ := copyEndDirect(t, in, input, copyEndHolder)
			requireUnaccounted(t, rig, in.reason, "dispatch_no_notice", input)
			lines := linesIn(rig.harness.logs.String(), bus.KeptCopyEndedLine, map[string]any{"event_id": input.EventID, "target_session": copyEndPrevious})
			if len(lines) != 1 {
				t.Fatalf("the ERROR line of the direct copy's end does not name session %s, which it was sent to:\n%s", copyEndPrevious, rig.harness.logs.String())
			}
		})
	}
}

func requireExpiryNotice(t *testing.T, rig *copyEndRig, role, reason string, input contracts.Envelope, keptFor bool) {
	t.Helper()
	ctx := testwait.Context(t)
	stored, err := rig.harness.client.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read role %s's expiry notice: %v", role, err)
	}
	refusal, err := outbox.ExpiryNoticeRefusal(ctx, rig.harness.client, stored)
	if err != nil {
		t.Fatalf("Dispatch's reader of the notice: %v", err)
	}
	if keptFor != (refusal != "") {
		t.Fatalf("Dispatch's reader refuses the notice %s with %q; want a refusal only for a copy kept for a time Dispatch asked (%t)", stored.Data, refusal, keptFor)
	}
	series := `test_role_kept_expiry_notices{result="stored",reason="` + reason + `"}`
	if got := rig.count(t, series); got != 1 {
		t.Fatalf("%s counts %d, want 1; metrics:\n%s", series, got, metricsBody(t, rig.harness))
	}
	if got := rig.count(t, deadLettersSeries(reason)); got != 0 {
		t.Fatalf("%s counts %d, want no dead letter for Dispatch's copy", deadLettersSeries(reason), got)
	}
	if lines := linesIn(rig.harness.logs.String(), bus.KeptCopyEndedLine, map[string]any{"level": "ERROR", "event_id": input.EventID}); len(lines) != 0 {
		t.Fatalf("the end of Dispatch's kept copy logged at ERROR: %v", lines)
	}
}
