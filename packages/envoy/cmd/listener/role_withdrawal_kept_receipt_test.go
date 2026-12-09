package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runKeptWithdrawalReceipts(t *testing.T) {
	t.Helper()
	t.Run("kept receipt meaning", func(t *testing.T) {
		for _, state := range []string{"valid foreign sender", "wrong key", "wrong role", "metadata", "malformed", "missing", "expired", "cursor ended"} {
			t.Run(state, func(t *testing.T) {
				rig := newCrashRig(t)
				const target, holder, role, key = "ses_kept_receipt_target", "ses_kept_receipt_holder", "kept-receipt", "kept-receipt-key"
				rig.gone(target)
				rig.gone(holder)
				release, ok := rig.cfg().roleKeepDrains.hold(testwait.Context(t), role)
				if !ok {
					t.Fatal("hold the kept receipt fixture")
				}
				defer release()
				setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
				rig.claim(rig.away, holder, role)
				item := contracts.AgentSendEnvelope(target, key, contracts.Message{SourceSession: "ses_foreign_sender", Text: "foreign sender's private words"})
				item.Role = role
				logicalKey := item.DedupeKey
				switch state {
				case "wrong key":
					item.DedupeKey += "-foreign"
				case "wrong role":
					item.Role = "another-role"
				}
				data, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				if state == "metadata" {
					data = []byte(`{"kind":"withdrawn","role":"kept-receipt","event_id":"metadata","dedupe_key":"` + logicalKey + `"}`)
				}
				if state == "malformed" {
					data = []byte("{")
				}
				original, err := rig.cfg().client.PublishRetained(testwait.Context(t), bus.KeptRoleSubject(role), data, bus.KeptMsgID(logicalKey, role))
				if err != nil {
					t.Fatal(err)
				}
				if state == "missing" {
					if err := rig.cfg().client.JS().DeleteMsg(bus.Stream, original.Sequence); err != nil {
						t.Fatal(err)
					}
				}
				if state == "expired" {
					rig.clock.advance(roleKeepWindow)
				}
				if state == "cursor ended" {
					if _, err := rig.cfg().client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(role), mustJSON(t, bus.KeptRoleCursor{Kept: original.Sequence}), 0); err != nil {
						t.Fatal(err)
					}
				}
				answer := indexMarkedSend(t, rig, target, role, key)
				contradictory := state == "wrong key" || state == "wrong role" || state == "metadata" || state == "malformed"
				if contradictory {
					requireIndexUnavailable(t, answer)
					// Count raw records: the malformed record is one no envelope decode reads.
					if got := countStoredMatching(t, rig, bus.KeptRoleSubject(role), func(bus.StoredMessage) bool { return true }); got != 1 {
						t.Fatalf("contradictory kept record manufactured an accepted after-copy: stored=%d", got)
					}
					return
				}
				if answer.Code != http.StatusAccepted {
					t.Fatalf("legitimate kept receipt transition: %d %s", answer.Code, answer.Body.String())
				}
				if state == "valid foreign sender" {
					var actual struct {
						contracts.Envelope
						Duplicate bool `json:"duplicate"`
					}
					if err := json.Unmarshal(answer.Body.Bytes(), &actual); err != nil {
						t.Fatal(err)
					}
					if actual.EventID != item.EventID || !actual.Duplicate || actual.SourceSession != "" || actual.PayloadSummary != "" || actual.Payload != "" {
						t.Fatalf("kept duplicate lost stored identity or sender redaction: %s", answer.Body.String())
					}
				}
			})
		}
	})
}
