package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runWithdrawalAuditRepairs(t *testing.T) {
	t.Helper()
	t.Run("RD5", func(t *testing.T) {
		t.Run("sender-selected-withdrawn-key", func(t *testing.T) {
			client := setupPublishTestClient(t)
			const role = "audit-user-key"
			item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "an ordinary kept message")
			item.DedupeKey = "withdrawn.customer-selected-key"
			if _, err := client.PublishStoredAck(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
				t.Fatal(err)
			}
			audit, err := auditWithdrawalIndex(testwait.Context(t), client)
			if err != nil || !audit.Complete || audit.Missing.Count != 0 || countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored) != 0 {
				t.Fatalf("sender-selected key was mistaken for a listener mark: %+v %v", audit, err)
			}
		})
		t.Run("malformed-minted-mark", func(t *testing.T) {
			client := setupPublishTestClient(t)
			item, original := indexOriginal(t, client, "ses_malformed_mark", "audit-malformed")
			mark := withdrawnFrame(item, "wrong-key", original.Sequence)
			if _, err := client.PublishStoredAck(testwait.Context(t), bus.KeptRoleSubject("audit-malformed"), mark, takenFrameMsgID("right-key", "audit-malformed", original.Sequence)); err != nil {
				t.Fatal(err)
			}
			audit, err := auditWithdrawalIndex(testwait.Context(t), client)
			if err == nil || audit.Complete {
				t.Fatalf("malformed listener-minted mark was suppressed: %+v", audit)
			}
		})
	})
	t.Run("RD6", func(t *testing.T) {
		for _, name := range []string{"late-legacy-mark", "KeptAt", "prompt-mark"} {
			t.Run(name, func(t *testing.T) {
				client := setupPublishTestClient(t)
				const role = "audit-eligibility"
				item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "legacy eligibility")
				item.DedupeKey = contracts.RoleForwardDedupePrefix + item.DedupeKey
				if name == "late-legacy-mark" {
					item.IssuedAt -= lateFrameAge.Milliseconds()
				}
				if name == "KeptAt" {
					at := contracts.NowMillis()
					item.KeptAt = &at
				}
				subject := contracts.LegacyAgentSubject("ses_audit_eligibility")
				original, err := client.PublishStoredAck(testwait.Context(t), subject, item, bus.ForwardMsgID(item.DedupeKey, subject))
				if err != nil {
					t.Fatal(err)
				}
				key := item.DedupeKey[len(contracts.RoleForwardDedupePrefix):]
				if _, err := client.PublishStoredAck(testwait.Context(t), bus.KeptRoleSubject(role), withdrawnFrame(item, key, original.Sequence), takenFrameMsgID(key, role, original.Sequence)); err != nil {
					t.Fatal(err)
				}
				audit, err := auditWithdrawalIndex(testwait.Context(t), client)
				want := 0
				if name == "prompt-mark" {
					want = 1
				}
				if err != nil || !audit.Complete || audit.Missing.Count != want || countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored) != 0 {
					t.Fatalf("prompt-only audit write set: want %d, got %+v %v", want, audit, err)
				}
				if want == 1 && audit.Missing.Frames[0] != (withdrawalSelection{Role: role, FrameSequence: original.Sequence}) {
					t.Fatalf("wrong exact write set: %+v", audit.Missing)
				}
			})
		}
	})
	t.Run("R5", func(t *testing.T) {
		t.Run("obsolete-index-fact", func(t *testing.T) {
			client := setupPublishTestClient(t)
			original, mark := legacyIndexFixture(t, client, "ses_obsolete_index", "audit-obsolete")
			indexFixture(t, client, nil, original, func(f *withdrawalFact) { f.LegacyMark = mark.Sequence })
			if err := client.JS().DeleteMsg(bus.Stream, original.Sequence); err != nil {
				t.Fatal(err)
			}
			audit, err := auditWithdrawalIndex(testwait.Context(t), client)
			if err != nil || !audit.Complete || audit.Missing.Count != 0 || countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored) != 1 {
				t.Fatalf("authoritatively absent indexed original was not obsolete: %+v %v", audit, err)
			}
			for _, e := range audit.Evidence {
				if e.State != "obsolete" {
					t.Fatalf("absence classifications disagree: %+v", audit.Evidence)
				}
			}
		})
		t.Run("unreadable-is-not-obsolete", func(t *testing.T) {
			client := setupPublishTestClient(t)
			_, original := indexOriginal(t, client, "ses_unreadable_index", "audit-unreadable")
			indexFixture(t, client, nil, original, nil)
			relay := testnats.StartUnansweredRelayOn(t, client.Connection().ConnectedUrl(), "$JS.API.STREAM.MSG.GET."+bus.Stream)
			reader, err := bus.Connect([]string{relay.URL()}, heldClient(t)...)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			relay.PassThenDrop(3, 1) // Both kept scans and the index scan answer; the original's exact read is withheld.
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			type result struct {
				audit withdrawalAudit
				err   error
			}
			done := make(chan result, 1)
			go func() { a, e := auditWithdrawalIndex(ctx, reader); done <- result{a, e} }()
			testwait.Eventually(t, "the indexed original read to be withheld", func() bool { return relay.Sent() == 4 })
			cancel()
			got := testwait.Receive(t, "the incomplete audit to return", done)
			if got.err == nil || got.audit.Complete {
				t.Fatalf("unreadable index original became obsolete: %+v %v", got.audit, got.err)
			}
			if len(got.audit.Evidence) != 1 || got.audit.Evidence[0].State != "unknown" {
				t.Fatalf("an unreadable original was classified as obsolete: %+v", got.audit.Evidence)
			}
		})
	})
}
