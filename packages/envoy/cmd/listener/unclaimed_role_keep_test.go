package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
)

const auditLegionRole = "legion-infra-infra-204-tester"

func withAuditHandoff(t *testing.T, d *listenerDeps) {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), d.client.Conn, legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: "ses-old-tester", LegionProject: "infra", Issue: "INFRA-204", Role: "tester",
		RoleToken: auditLegionRole, Title: "Legion tester · INFRA-204", Harness: "omp",
		StartedAt: "2026-10-26T03:00:00Z",
	}); err != nil {
		t.Fatalf("record the stopped tester: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}
	wrapped := newLegionAgentRegistry(agents)
	d.legionAgents = wrapped
	d.handoff = &legionHandoff{client: d.client, registry: d.registry, sessions: d.sessions, agents: wrapped, logger: logging.New("audit")}
	d.delivery.handoff = d.handoff
}

func TestAuditAPublishToALegionRoleWithNoEntryIsStillKeptForItsNextHolder(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	withAuditHandoff(t, d)
	const noEntryRole = "legion-infra-infra-204-reviewer"

	recorder, answer := publishToRole(t, d, noEntryRole,
		`{"topic":"`+contracts.RoleTopicPrefix+noEntryRole+`","source":"agent","source_session":"ses-architect","message":"the review's next round starts at abc123"}`)
	if recorder.Code != http.StatusAccepted || !answer.Kept || answer.KeptReason != "unclaimed" {
		t.Fatalf("publish to an unclaimed Legion role with no registry entry: status %d, kept %t, reason %q, body %s; want 202 kept unclaimed so the role's next holder is handed it",
			recorder.Code, answer.Kept, answer.KeptReason, recorder.Body.String())
	}
	waitForKeptRoleMessage(t, client, noEntryRole, answer.EventID)

	recorder, _ = publishToRole(t, d, auditLegionRole,
		`{"topic":"`+contracts.RoleTopicPrefix+auditLegionRole+`","source":"agent","source_session":"ses-architect","message":"what did the tests find?"}`)
	var handed handedPublishAnswer
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &handed) != nil || handed.Kept || handed.Recipient != "ses-old-tester" {
		t.Fatalf("control: publish to %s, whose newest entry is the stopped tester: status %d, body %s; want 200 handed off to ses-old-tester with nothing kept",
			auditLegionRole, recorder.Code, recorder.Body.String())
	}
}
