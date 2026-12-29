package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRoleForwardFinishedBodyIncludesTheStoredFields(t *testing.T) {
	t.Parallel()
	for _, limit := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[limit], func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			const sender, holder, role = "ses_body_sender", "ses_body_holder", "finished-body-live"
			state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Now()), sender)))
			holdDeliveryBounds(state.delivery)
			state.finishedBodyLimit = limit
			claimRoleFor(t, state.registry, state.sessions, holder, role, nil)
			if _, _, err := state.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: holder, MachineID: "test-machine", Role: role, ClientInstanceID: "body-instance"}); err != nil {
				t.Fatal(err)
			}
			claim, err := state.registry.RoleClaim(testwait.Context(t), role)
			if err != nil {
				t.Fatal(err)
			}
			stamp := senderStamp(context.Background(), state.clk(), state.registry, state.sessions, sender)
			build := func(text string) contracts.Envelope {
				item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset), contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+id.New())
				item.Sender = stamp
				return item
			}
			forward := func(text string) contracts.Envelope {
				send := roleSend{item: build(text), holderEpoch: claim.HolderEpoch()}
				return send.forwarded()
			}
			for _, size := range []int{copyrules.MaxFinishedBody, copyrules.MaxFinishedBody + 1} {
				text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, forward(text))) }, size)
				if bare := readersFormSize(t, marshalListenerEnvelope(t, build(text))); bare >= copyrules.MaxFinishedBody {
					t.Fatalf("fixture already takes %d bytes before the forward fields", bare)
				}
				before := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(holder))
				answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return publishHandler(state, logger) }, postJSON(publishRoute, sendBody(map[string]any{
					"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender, "keep": false, "message": text,
				})).WithContext(testwait.Context(t)))
				if limit && size > copyrules.MaxFinishedBody {
					if answer.Code != http.StatusRequestEntityTooLarge {
						t.Fatalf("stored role forward past finished-body limit: status %d, want 413; %.300s", answer.Code, answer.Body.String())
					}
					assertRecordFields(t, record, map[string]any{"outcome": "too_large"})
					if after := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(holder)); after != before {
						t.Fatalf("refused role forward stored %d copies", after-before)
					}
					continue
				}
				if answer.Code != http.StatusOK {
					t.Fatalf("role forward of %d bytes: status %d; %.300s", size, answer.Code, answer.Body.String())
				}
				stored := inventoryLastStored(t, client, contracts.LegacyAgentSubject(holder))
				var got contracts.Envelope
				if err := json.Unmarshal(stored.Data, &got); err != nil {
					t.Fatal(err)
				}
				if readersFormSize(t, stored.Data) != size || got.HolderEpoch == nil || got.Payload != text || !strings.HasPrefix(got.DedupeKey, roleForwardDedupePrefix) {
					t.Fatalf("stored role forward size %d, epoch %v, payload bytes %d; want size %d and whole forward", readersFormSize(t, stored.Data), got.HolderEpoch, len(got.Payload), size)
				}
			}
		})
	}
}

func TestFinishedBodyLimitKeepsTheKeyedWireLimitBeforeTheSenderCharge(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const sender, target = "ses_key_sender", "ses_key_target"
	state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Now()), sender, target)))
	state.finishedBodyLimit = true
	state.senderLimit = newSenderLimit(1, 1, func() time.Time { return senderLimitStart })
	key := strings.Repeat("k", 600_000)
	item := contracts.AgentSendEnvelope(target, key, listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: "fits"}, contracts.ExpectsReplyUnset))
	if _, large, err := copyrules.FinishedBody(item); err != nil || large {
		t.Fatalf("keyed fixture finished body: large %t, %v", large, err)
	}
	if err := client.TooLargeToPublishByKey(item); err == nil {
		t.Fatal("keyed fixture fits the wire limit")
	}
	call := func(fields map[string]any) (int, map[string]any) {
		answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return sendHandler(state, logger) }, postJSON(sendRoute, sendBody(fields)).WithContext(testwait.Context(t)))
		return answer.Code, record
	}
	before := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(target))
	status, record := call(map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": "fits", "idempotency_key": key})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("keyed wire-limit refusal status %d, want 413", status)
	}
	assertRecordFields(t, record, map[string]any{"outcome": "too_large"})
	if after := inventoryStoredCount(t, client, contracts.LegacyAgentSubject(target)); after != before {
		t.Fatalf("wire-limit refusal stored %d copies", after-before)
	}
	status, _ = call(map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": "small"})
	if status != http.StatusOK {
		t.Fatalf("wire-limit refusal charged the sender: small send status %d, want 200", status)
	}
}
