package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestADuplicateSendFindsItsCopyUnderEitherForm(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	rig.deps.dispatchPrincipal = testDispatchPrincipal
	for _, row := range []struct{ name, first, second string }{
		{"queued legacy copy before project send", "", "INFRA"},
		{"project copy before legacy send", "INFRA", ""},
		{"no-project copy before legacy send", contracts.NoProject, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			target, key := "ses_copy_forms_"+id.New(), id.New()
			rig.live(t, target, nil)
			first := contracts.AgentSendEnvelope(target, row.first, key, contracts.Message{Source: "dispatch", SourceSession: "ses_copy_forms_sender", Text: countedMessage})
			if _, err := rig.harness.client.PublishAckWithin(testwait.Context(t), first); err != nil {
				t.Fatal(err)
			}
			fields := map[string]any{"source": "dispatch", "idempotency_key": key}
			if row.second != "" {
				fields["project"] = row.second
			}
			request := rig.sendRequestFrom(t, "ses_copy_forms_sender", target, fields)
			request = request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal))
			answer := serveLimited(t, rig.mux, rig.harness.logs.String, request)
			answer.requireStatus(t, row.name, http.StatusOK)
			var sent listenerwire.SendResponse
			if err := json.Unmarshal([]byte(answer.raw), &sent); err != nil {
				t.Fatal(err)
			}
			if !sent.Duplicate || sent.EventID != first.EventID || sent.Topic != first.Topic {
				t.Fatalf("duplicate answer %s, want the first envelope %s on %s", answer.raw, first.EventID, first.Topic)
			}
			if copies := storedAgentCopies(t, rig.harness.client, target); copies != 1 {
				t.Fatalf("stream holds %d messages for this one delivery, want 1", copies)
			}
		})
	}
}
