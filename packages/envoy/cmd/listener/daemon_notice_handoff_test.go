package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// A role publish that carries "handoff": false, as every publish of the daemon does
// (notify.HTTPPublisher in packages/daemon), is never handed to a stopped Legion agent's daemon:
// with keep false and no live holder it is refused 404 unclaimed, each time it is sent, so the
// daemon's outbox row keeps its retry, and nothing is kept for the role. The control first sends
// the same publish without the field to the same stopped agent and sees it handed off, so the
// refusals cannot pass because the registry or the project's answering record was out of the
// test's sight.
func TestADaemonNoticeToAStoppedAgentIsRefusedInsteadOfHandedOff(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	entry := legionAgentEntry("ses_stopped_daemon_notice", "INFRA-208", "tester")
	withLegionAgent(t, d, entry, handoffRegistryOptions(t)...)
	d.handoff.clock = heldToTheGiveUp(t)
	keep, handoff := false, false
	payload := `{"head":"sha-1","kind":"conflict"}`
	body := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Message: "the pull request conflicts with its base", Payload: &payload, DedupeKey: "control-default-handoff"},
		Topic:       contracts.RoleTopicPrefix + entry.RoleToken,
		Keep:        &keep,
	}
	publish := func() (int, []byte) {
		t.Helper()
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		response, _ := publishToRole(t, d, entry.RoleToken, string(wire))
		return response.Code, response.Body.Bytes()
	}

	status, answer := publish()
	var accepted listenerwire.PublishResponse
	if status != http.StatusOK || json.Unmarshal(answer, &accepted) != nil || accepted.Recipient != entry.SessionID || accepted.Holder != "" {
		t.Fatalf("control: a publish without the handoff field returned %d %s, want a hand-off to %s and no live holder", status, answer, entry.SessionID)
	}
	if count, _ := handoffs(t, client, entry.SessionID); count != 1 {
		t.Fatalf("control: the stream holds %d hand-offs, want 1", count)
	}

	body.Handoff = &handoff
	body.DedupeKey = "legion-outbox:conflict-notice"
	for attempt := range 3 {
		status, answer = publish()
		var refusal struct {
			Reason string `json:"reason"`
		}
		if status != http.StatusNotFound || json.Unmarshal(answer, &refusal) != nil || refusal.Reason != "unclaimed" {
			t.Fatalf("attempt %d: a daemon notice returned %d %s, want 404 unclaimed so its outbox row retries", attempt+1, status, answer)
		}
		if count, _ := handoffs(t, client, entry.SessionID); count != 1 {
			t.Fatalf("attempt %d: the stream holds %d hand-offs, want only the control's 1", attempt+1, count)
		}
		assertNothingKept(t, client, entry.RoleToken)
	}
}
