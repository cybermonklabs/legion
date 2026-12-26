package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runMismatchedWithdrawalWinners(t *testing.T) {
	t.Helper()
	t.Run("mismatched canonical winner", func(t *testing.T) {
		t.Parallel()
		for _, mismatch := range []string{"key", "role", "empty event", "identity class", "provenance", "metadata", "malformed", "subject", "message id"} {
			t.Run(mismatch, func(t *testing.T) {
				t.Parallel()
				rig := newCrashRig(t)
				const a, b, role = "ses_mismatch_old", "ses_mismatch_new", "winner-mismatch"
				rig.gone(a)
				rig.gone(b)
				setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
				rig.claim(rig.away, a, role)
				logical := contracts.MessageEnvelope(contracts.Message{Source: "github", Text: "the withdrawn upstream event"}, contracts.RoleTopicPrefix+role, "github.delivery")
				logical.SourceEventID = "delivery"
				oldForward := roleForward{item: logical, sessionID: a}
				oldSubject := contracts.LegacyAgentSubject(a)
				ack, err := rig.cfg().client.PublishStoredAck(testwait.Context(t), oldSubject, oldForward.forwarded(), oldForward.msgID(oldSubject))
				if err != nil {
					t.Fatal(err)
				}
				original, err := readStoredAt(testwait.Context(t), rig.cfg().client, oldSubject, ack.Sequence)
				if err != nil {
					t.Fatal(err)
				}
				indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
				rig.claim(rig.away, b, role)
				forward := roleForward{item: logical, sessionID: b}
				foreign := forward.forwarded()
				subject := contracts.LegacyAgentSubject(b)
				msgID := forward.msgID(subject)
				switch mismatch {
				case "key":
					foreign.DedupeKey += "-foreign"
				case "role":
					foreign.Topic = contracts.RoleTopicPrefix + "another-role"
				case "empty event":
					foreign.EventID = ""
				case "identity class":
					foreign.Source = "agent"
				case "provenance":
					foreign.SourceSession = "ses_another_sender"
				case "subject":
					subject = contracts.LegacyAgentSubject("ses_foreign_subject")
				}
				data := mustJSON(t, foreign)
				if mismatch == "metadata" {
					data = []byte(`{"kind":"withdrawn","role":"winner-mismatch","dedupe_key":"` + foreign.DedupeKey + `","event_id":"metadata"}`)
				}
				if mismatch == "malformed" {
					data = []byte("{")
				}
				if mismatch == "message id" {
					// JetStream deduplicates on Nats-Msg-Id, and the bus reads stored.MsgID from that header,
					// so a copy published first under another id is never read back. Instead the stream's
					// answer to every forward of this frame, the pass's and the relays' alike, names the
					// identical frame stored under another id.
					stored, err := rig.cfg().client.PublishRetained(testwait.Context(t), subject, data, msgID+"-foreign")
					if err != nil {
						t.Fatal(err)
					}
					rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
						if item.DedupeKey == foreign.DedupeKey {
							ack.Sequence = stored.Sequence
						}
						return ack, nil
					})
				} else if _, err := rig.cfg().client.PublishRetained(testwait.Context(t), subject, data, msgID); err != nil {
					t.Fatal(err)
				}
				records, err := rig.cfg().client.TakeoverRecords(testwait.Context(t), role)
				if err != nil || len(records) != 1 {
					t.Fatalf("takeover records: %+v %v", records, err)
				}
				result, err := runTakeoverPass(testwait.Context(t), rig.cfg(), records[0])
				if err == nil || result.record.Record.Next > original.Sequence {
					t.Errorf("mismatched winner credited recovery and advanced the takeover: next=%d original=%d err=%v", result.record.Record.Next, original.Sequence, err)
				}
				stand := rig.relayed(a, answerDone)
				if got := framesOf(rig.throughMarker(stand, a), "the withdrawn upstream event"); len(got) != 0 {
					t.Errorf("mismatched winner let the withdrawn original reach its former holder: %v", frameEvents(got))
				}
				if floor := processedAckFloor(t, rig, a); floor >= original.Sequence {
					t.Fatalf("mismatched canonical winner acknowledged the old original: floor=%d original=%d", floor, original.Sequence)
				}
			})
		}
	})
}

// runRecoveryVerdicts is the recovery verdict table. Each row recovers a withdrawn prompt original
// with a valid fact through the pass of its previous holder's takeover record, inspects what the
// stream stored for the role's holder, and reads the previous holder's actual session consumer for
// the original's acknowledgement floor.
func runRecoveryVerdicts(t *testing.T) {
	t.Helper()
	t.Run("recovery_declines_an_echo", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t)
		const a, source, b, role = "ses_verdict_echo_old", "ses_verdict_echo_source", "ses_verdict_echo_new", "verdict-echo"
		rig.gone(a)
		rig.gone(source)
		rig.gone(b)
		rig.claim(rig.away, a, role)
		item := verdictEnvelope(role, source, "the echoed role event", nil)
		original := verdictOriginal(t, rig, a, item)
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		rig.claim(rig.away, source, role)
		previous := requireRecoveryRefused(t, rig, item, original, a, source, role, 0)
		rig.claim(rig.away, b, role)
		requireOneRecovery(t, rig, previous, item, original, a, b, role)
	})
	t.Run("recovery_requires_an_advertised_mode", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t)
		const a, b, role = "ses_verdict_mode_old", "ses_verdict_mode_new", "verdict-mode"
		rig.gone(a)
		registerAdvertising(rig, rig.away, b, "aside", "btw")
		rig.claim(rig.away, a, role)
		payload := `{"text":"the steered role event","delivery":{"mode":"steer"}}`
		item := verdictEnvelope(role, "", "the steered role event", &payload)
		original := verdictOriginal(t, rig, a, item)
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		rig.claim(rig.away, b, role)
		previous := requireRecoveryRefused(t, rig, item, original, a, b, role, 0)
		registerAdvertising(rig, rig.away, b, "aside", "btw", "steer")
		requireOneRecovery(t, rig, previous, item, original, a, b, role, "aside", "btw", "steer")
	})
	t.Run("recovery_declines_an_unreadable_mode", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t)
		const a, b, role = "ses_verdict_unreadable_old", "ses_verdict_unreadable_new", "verdict-unreadable"
		rig.gone(a)
		registerAdvertising(rig, rig.away, b, "aside", "btw", "steer")
		rig.claim(rig.away, a, role)
		payload := `{"text":"the ambiguous role event","delivery":{"mode":"steer"},"Delivery":{"mode":"aside"}}`
		item := verdictEnvelope(role, "", "the ambiguous role event", &payload)
		if _, err := payloadDeliveryMode(item.Payload); err == nil {
			t.Fatal("the row's payload has a delivery mode the listener reads")
		}
		original := verdictOriginal(t, rig, a, item)
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		rig.claim(rig.away, b, role)
		requireRecoveryRefused(t, rig, item, original, a, b, role, 0)
	})
	t.Run("recovery_does_not_treat_seen_as_storage", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t)
		const a, b, role = "ses_verdict_seen_old", "ses_verdict_seen_new", "verdict-seen"
		rig.gone(a)
		rig.gone(b)
		rig.claim(rig.away, a, role)
		item := verdictEnvelope(role, "", "the role event the caches remember", nil)
		original := verdictOriginal(t, rig, a, item)
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		rig.claim(rig.away, b, role)
		frame, err := readRoleFrame(original.Data)
		if err != nil {
			t.Fatal(err)
		}
		key := bus.MsgIDKey(recoveryMessage(roleStoredFrame{frame: frame.envelope(), stored: original}))
		cfg := rig.cfg()
		cfg.dedupeCache.Record(key, b)
		cfg.attemptCache.Record(key, b)
		if !cfg.dedupeCache.Seen(key, b) || !cfg.attemptCache.Seen(key, b) {
			t.Fatalf("the delivery and attempt caches do not hold key %s for %s", key, b)
		}
		requireOneRecovery(t, rig, nil, item, original, a, b, role)
	})
	t.Run("ineligible_recovery_keeps_ownership_until_its_existing_bound", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t)
		const a, source, role = "ses_verdict_bound_old", "ses_verdict_bound_source", "verdict-bound"
		rig.gone(a)
		rig.gone(source)
		rig.claim(rig.away, a, role)
		item := verdictEnvelope(role, source, "the role event its own sender holds", nil)
		original := verdictOriginal(t, rig, a, item)
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		rig.claim(rig.away, source, role)
		// A winner an earlier attempt may have stored under the id recovery would use. Recovery
		// has no record of it and reads none.
		sourceSubject := contracts.LegacyAgentSubject(source)
		possible := roleForward{item: item, sessionID: source}
		winner, err := rig.cfg().client.PublishStoredAck(rig.ctx, sourceSubject, possible.forwarded(), possible.msgID(sourceSubject))
		if err != nil {
			t.Fatal(err)
		}
		forwards := make(chan contracts.Envelope, 16)
		hold := func(forwarded contracts.Envelope) {
			if forwarded.EventID == item.EventID {
				select {
				case forwards <- forwarded:
				default:
				}
			}
		}
		rig.hold.Store(&hold)
		t.Cleanup(func() { rig.hold.Store(nil) })
		previous := requireRecoveryRefused(t, rig, item, original, a, source, role, 1)
		issued := time.UnixMilli(item.IssuedAt)
		for _, at := range []time.Time{issued.Add(roleHoldBound), issued.Add(roleHoldBound + time.Millisecond)} {
			rig.clock.set(at)
			next, err := verdictPass(t, rig, role, a)
			if !errors.Is(err, errLateFrameUnsettled) || next > original.Sequence {
				t.Fatalf("at %s past the original's issue the ineligible recovery settled the takeover: next=%d original=%d err=%v", at.Sub(issued), next, original.Sequence, err)
			}
		}
		if len(forwards) != 0 {
			t.Fatalf("recovery forwarded the original %d times to a holder it may not have", len(forwards))
		}
		if got := rig.stored(sourceSubject); len(got) != 1 || got[0].seq != winner.Sequence {
			t.Fatalf("%s's subject holds %+v, want only the earlier possible winner at %d", source, got, winner.Sequence)
		}
		if got := framesOf(rig.throughMarker(previous, a), item.PayloadSummary); len(got) != 0 {
			t.Fatalf("the withdrawn original reached its previous holder: %v", frameEvents(got))
		}
		if floor := processedAckFloor(t, rig, a); floor >= original.Sequence {
			t.Fatalf("the ineligible recovery acknowledged the original: floor=%d original=%d", floor, original.Sequence)
		}
		if got := rig.kept(role); len(got) != 0 {
			t.Fatalf("the ineligible recovery kept copies %v", got)
		}
		if logs := rig.harness.logs.String(); strings.Contains(logs, "dead letter") {
			t.Fatalf("the ineligible recovery answered the sender as failed:\n%s", logs)
		}
	})
	t.Run("replacement_without_topic_stays_unsettled", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t)
		const a, b, role = "ses_verdict_topic_old", "ses_verdict_topic_new", "verdict-topic"
		rig.gone(a)
		rig.gone(b)
		rig.claim(rig.away, a, role)
		item := verdictEnvelope(role, "", "the role event whose replacement has no topic", nil)
		item.Role = role
		original := verdictOriginal(t, rig, a, item)
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		rig.claim(rig.away, b, role)
		forward := roleForward{item: item, sessionID: b}
		subject := contracts.LegacyAgentSubject(b)
		topicless := forward.forwarded()
		topicless.Topic = ""
		if storedFrameRole(topicless, "") != role {
			t.Fatal("the topic-less receipt must keep every identity field of the replacement")
		}
		if _, err := rig.cfg().client.PublishRetained(rig.ctx, subject, mustJSON(t, topicless), forward.msgID(subject)); err != nil {
			t.Fatal(err)
		}
		requireRecoveryRefused(t, rig, item, original, a, b, role, 1)
	})
	t.Run("takeover_copy_without_topic_stays_unsettled", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t)
		const a, b, role = "ses_verdict_copy_old", "ses_verdict_copy_new", "verdict-copy"
		rig.gone(a)
		rig.gone(b)
		rig.claim(rig.away, a, role)
		item := verdictEnvelope(role, "", "the role event whose takeover copy has no topic", nil)
		item.Role = role
		original := verdictOriginal(t, rig, a, item)
		rig.claim(rig.away, b, role)
		frame, err := readRoleFrame(original.Data)
		if err != nil {
			t.Fatal(err)
		}
		forwarded := frame.envelope()
		key := strings.TrimPrefix(forwarded.DedupeKey, contracts.RoleForwardDedupePrefix)
		copied := forwarded
		copied.DedupeKey = takenFrameDedupeKey(key, original.Sequence)
		copied.Topic = ""
		lane := bus.KeptRoleSubject(role)
		if _, err := rig.cfg().client.PublishRetained(rig.ctx, lane, mustJSON(t, copied), takenFrameMsgID(key, role, original.Sequence)); err != nil {
			t.Fatal(err)
		}
		next, err := verdictPass(t, rig, role, a)
		if !errors.Is(err, errLateFrameUnsettled) || next > original.Sequence {
			t.Fatalf("a topic-less takeover copy settled the takeover: next=%d original=%d err=%v", next, original.Sequence, err)
		}
		if got := rig.kept(role); len(got) != 1 {
			t.Fatalf("role %s's kept lane holds %v, want only the topic-less copy", role, got)
		}
		stand := rig.relayed(a, answerDone)
		if got := framesOf(rig.throughMarker(stand, a), item.PayloadSummary); len(got) != 0 {
			t.Fatalf("the original reached its previous holder: %v", frameEvents(got))
		}
		if floor := processedAckFloor(t, rig, a); floor >= original.Sequence {
			t.Fatalf("a topic-less takeover copy acknowledged the original: floor=%d original=%d", floor, original.Sequence)
		}
		t.Run("valid legacy mark", func(t *testing.T) {
			rig := newCrashRig(t)
			const holder, role = "ses_verdict_mark", "verdict-mark"
			ctx, cfg := rig.ctx, rig.cfg()
			item := verdictEnvelope(role, "", "the late role event a legacy mark withdrew", nil)
			item.IssuedAt = time.Now().Add(-lateFrameAge - time.Minute).UnixMilli()
			original := verdictOriginal(t, rig, holder, item)
			frame, err := readRoleFrame(original.Data)
			if err != nil {
				t.Fatal(err)
			}
			forwarded := frame.envelope()
			if !frameStoredLate(forwarded, original.Time) {
				t.Fatal("the legacy mark's original is not stored late")
			}
			key := strings.TrimPrefix(forwarded.DedupeKey, contracts.RoleForwardDedupePrefix)
			mark := withdrawnFrame(forwarded, key, original.Sequence)
			if _, err := cfg.client.PublishRetained(ctx, bus.KeptRoleSubject(role), mustJSON(t, mark), takenFrameMsgID(key, role, original.Sequence)); err != nil {
				t.Fatal(err)
			}
			ack, err := keepTakenRoleFrame(ctx, cfg, role, forwarded, original.Sequence, original.Keep)
			if err != nil || !ack.Duplicate {
				t.Fatalf("the copy of the late original did not meet its legacy mark: %+v %v", ack, err)
			}
			if err := takenRoleFrameOutcome(ctx, cfg, role, roleStoredFrame{frame: forwarded, stored: original}, ack); err != nil {
				t.Fatalf("a valid legacy mark did not settle its late original: %v", err)
			}
		})
	})
}

// newVerdictRig is a crash rig whose claims start no handover, so only the row's own passes and
// relays read a previous holder's subject.
func newVerdictRig(t *testing.T) *crashRig {
	t.Helper()
	rig := newCrashRig(t)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	return rig
}

// verdictEnvelope is a role message of role from source, carrying payload when it is not nil,
// under a key of the row's own that names no upstream event.
func verdictEnvelope(role, source, text string, payload *string) contracts.Envelope {
	return contracts.MessageEnvelope(contracts.Message{SourceSession: source, Text: text, Payload: payload}, contracts.RoleTopicPrefix+role, "verdict."+role)
}

// verdictOriginal stores item on holder's agent subject as the role lane forwards it
// (roleForward.forwarded and msgID) and returns the record the stream holds.
func verdictOriginal(t *testing.T, rig *crashRig, holder string, item contracts.Envelope) bus.StoredMessage {
	t.Helper()
	forward := roleForward{item: item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	ack, err := rig.cfg().client.PublishStoredAck(rig.ctx, subject, forward.forwarded(), forward.msgID(subject))
	if err != nil {
		t.Fatal(err)
	}
	original, err := readStoredAt(rig.ctx, rig.cfg().client, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	return original
}

// registerAdvertising registers sessionID in consumer mode through mux, advertising capabilities.
func registerAdvertising(rig *crashRig, mux *http.ServeMux, sessionID string, capabilities ...string) {
	rig.t.Helper()
	body := mustJSON(rig.t, map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          []string{},
		"capabilities":    capabilities,
		"delivery":        map[string]any{"consumer": true, "epoch": "epoch-1"},
	})
	if recorder := rig.send(mux, http.MethodPost, "/v1/interests/subscribe", string(body)); recorder.Code != http.StatusOK {
		rig.t.Fatalf("register %s advertising %v: status %d %s", sessionID, capabilities, recorder.Code, recorder.Body.String())
	}
}

// verdictPass runs the pass of role's takeover record of previous and returns the record's next
// frame as the pass left it, with the pass's error.
func verdictPass(t *testing.T, rig *crashRig, role, previous string) (uint64, error) {
	t.Helper()
	records, err := rig.cfg().client.TakeoverRecords(rig.ctx, role)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.Record.Previous == previous {
			result, err := runTakeoverPass(rig.ctx, rig.cfg(), record)
			return result.record.Record.Next, err
		}
	}
	t.Fatalf("no takeover record of role %s names %s: %+v", role, previous, records)
	return 0, nil
}

// requireRecoveryRefused requires the recovery of original to holder, whose judgment refuses it,
// to settle nothing: the pass of previous's takeover record stays unsettled at the original,
// holder's subject holds only the held records it held before, and previous's relay delivers
// nothing of the original and leaves it unacknowledged. It returns that relay's stand-in.
func requireRecoveryRefused(t *testing.T, rig *crashRig, item contracts.Envelope, original bus.StoredMessage, previous, holder, role string, held int) *sessionStandIn {
	t.Helper()
	next, err := verdictPass(t, rig, role, previous)
	if !errors.Is(err, errLateFrameUnsettled) || next > original.Sequence {
		t.Fatalf("refused recovery settled the takeover: next=%d original=%d err=%v", next, original.Sequence, err)
	}
	holderSubject := contracts.LegacyAgentSubject(holder)
	if got := rig.stored(holderSubject); len(got) != held {
		t.Fatalf("refused recovery left %d records on %s, want %d: %+v", len(got), holderSubject, held, got)
	}
	stand := rig.relayed(previous, answerDone)
	if got := framesOf(rig.throughMarker(stand, previous), item.PayloadSummary); len(got) != 0 {
		t.Fatalf("the withdrawn original reached its previous holder: %v", frameEvents(got))
	}
	if floor := processedAckFloor(t, rig, previous); floor >= original.Sequence {
		t.Fatalf("refused recovery acknowledged the original: floor=%d original=%d", floor, original.Sequence)
	}
	if got := rig.stored(holderSubject); len(got) != held {
		t.Fatalf("the previous holder's relay left %d records on %s, want %d: %+v", len(got), holderSubject, held, got)
	}
	return stand
}

// requireOneRecovery requires the recovery of original to recipient, an eligible holder: the pass
// of previous's takeover record moves past the original, recipient's subject holds one validated
// replacement, previous's relay, started again or for the first time where previousRelay is nil,
// acknowledges the original and delivers nothing of it, and recipient's own consumer, registered
// advertising capabilities, delivers the replacement once.
func requireOneRecovery(t *testing.T, rig *crashRig, previousRelay *sessionStandIn, item contracts.Envelope, original bus.StoredMessage, previous, recipient, role string, capabilities ...string) {
	t.Helper()
	next, err := verdictPass(t, rig, role, previous)
	if err != nil || next <= original.Sequence {
		t.Fatalf("recovery to the eligible holder did not move the takeover past the original: next=%d original=%d err=%v", next, original.Sequence, err)
	}
	requireOneWinner(t, rig, item, recipient, role)
	if previousRelay == nil {
		previousRelay = rig.relayed(previous, answerDone)
	} else {
		// Restart at the unchanged ack floor, so the relay meets the original again.
		rig.register(rig.mux, previous, "epoch-2")
	}
	if got := framesOf(rig.throughMarker(previousRelay, previous), item.PayloadSummary); len(got) != 0 {
		t.Fatalf("the recovered original reached its previous holder: %v", frameEvents(got))
	}
	awaitAcked(t, rig.consumers, previous, original.Sequence)
	requireOneWinner(t, rig, item, recipient, role)
	stand := startSessionStandIn(t, rig.url, recipient, answerDone)
	registerAdvertising(rig, rig.mux, recipient, capabilities...)
	if got := framesOf(rig.throughMarker(stand, recipient), item.PayloadSummary); len(got) != 1 || got[0].item.EventID != item.EventID {
		t.Fatalf("%s received %v, want event %s once", recipient, frameEvents(got), item.EventID)
	}
}

// requireOneWinner requires recipient's agent subject to hold exactly one record, the validated
// replacement of item for role (validateRoleWinner).
func requireOneWinner(t *testing.T, rig *crashRig, item contracts.Envelope, recipient, role string) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(recipient)
	stored := rig.stored(subject)
	if len(stored) != 1 || stored[0].item.EventID != item.EventID {
		t.Fatalf("%s holds %+v, want one replacement of event %s", subject, stored, item.EventID)
	}
	actual, err := readStoredAt(rig.ctx, rig.cfg().client, subject, stored[0].seq)
	if err != nil {
		t.Fatal(err)
	}
	expected := roleForward{item: item, sessionID: recipient}
	if err := validateRoleWinner(roleStoredFrame{frame: stored[0].item, stored: actual}, expected.forwarded(), subject, expected.msgID(subject), role); err != nil {
		t.Fatalf("the replacement on %s is not the validated winner: %v", subject, err)
	}
}
