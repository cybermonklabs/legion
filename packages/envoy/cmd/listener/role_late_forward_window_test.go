package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
)

func TestASendPastAWithdrawnFrameReadsInAWindowOfItsOwn(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, role, agent = "ses_late_window_a", "legion-infra-infra-206-implementer", "ses_late_window_stopped_agent"
	const message = "a withdrawn forward whose send hands the message off"
	agents, err := legionagents.Open(t.Context(), rig.deps.client.Conn, legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: agent, LegionProject: "infra", Issue: "INFRA-206", Role: "implementer",
		RoleToken: role, Title: "Legion implementer · INFRA-206", Harness: "omp", StartedAt: "2026-10-26T03:00:00Z",
	}); err != nil {
		t.Fatalf("record the stopped implementer: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}
	wrapped := newLegionAgentRegistry(agents)
	rig.deps.legionAgents = wrapped
	rig.deps.handoff = &legionHandoff{client: rig.deps.client, registry: rig.deps.registry, sessions: rig.deps.sessions, agents: wrapped, logger: logging.New("late-window")}
	rig.deps.delivery.handoff = rig.deps.handoff

	_, first := heldLateForwardAnswer(t, rig, rig.mux, keyedRoleMessage(t, role, crashSender, message), a, "", role, message, true)
	var answer handedPublishAnswer
	if err := json.Unmarshal(first.Body.Bytes(), &answer); err != nil || first.Code != http.StatusOK || answer.Kept || answer.Recipient != agent {
		t.Fatalf("the send past the withdrawal answered %d %s, want 200 handing the message off to %s: its hand-off reads in a window of its own",
			first.Code, first.Body.String(), agent)
	}
	if marks := withdrawalMarks(t, rig, role, answer.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1", marks, answer.EventID)
	}
}
