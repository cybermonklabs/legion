package main

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
)

func TestAMessageToAStoppedAgentWhoseInterestNamesThisListenerIsHandedToItsDaemon(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const sessionID = "ses-stopped-architect"

	agents, err := legionagents.Open(t.Context(), harness.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: sessionID, LegionProject: "infra", Issue: "INFRA-204", Role: "architect",
		RoleToken: "legion-infra-infra-204-architect", Title: "Legion architect · INFRA-204",
		Harness: "omp", StartedAt: "2026-11-08T18:35:44Z",
	}); err != nil {
		t.Fatalf("record the stopped architect: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}

	cfg := harness.config
	wrapped := newLegionAgentRegistry(agents)
	cfg.handoff = &legionHandoff{
		client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
		agents: wrapped, logger: logging.NewWithWriter("test", harness.logs),
	}
	handler := durableTestHandler(t, cfg)

	if _, err := harness.registry.Upsert(store.Interest{
		SessionID: sessionID, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204",
	}, nil); err != nil {
		t.Fatalf("record the interest row the stopped agent left: %v", err)
	}

	item := envelopeFor(contracts.AgentTopicPrefix+sessionID, "dispatch-16", "dispatch")
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	item = item.ForBroker()
	handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})

	count, _ := handoffs(t, harness.client, sessionID)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs for the stopped agent %s, want one: a reply on its ask must reach its daemon, not be refused. The listener said:\n%s",
			count, sessionID, harness.logs.String())
	}
}
