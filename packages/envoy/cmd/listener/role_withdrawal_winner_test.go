package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runMismatchedWithdrawalWinners(t *testing.T) {
	t.Helper()
	t.Run("mismatched canonical winner", func(t *testing.T) {
		for _, mismatch := range []string{"key", "role", "empty event", "identity class", "provenance", "metadata", "malformed", "subject"} {
			t.Run(mismatch, func(t *testing.T) {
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
				if _, err := rig.cfg().client.PublishRetained(testwait.Context(t), subject, data, msgID); err != nil {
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
				floor := testwait.Until(t, "the old consumer to process its marker", func() (uint64, bool) {
					info, err := rig.consumers.Info(testwait.Context(t), a)
					if err != nil {
						t.Fatal(err)
					}
					return info.AckFloor.Stream, info.NumAckPending <= 1
				})
				if floor >= original.Sequence {
					t.Fatalf("mismatched canonical winner acknowledged the old original: floor=%d original=%d", floor, original.Sequence)
				}
			})
		}
	})
}
