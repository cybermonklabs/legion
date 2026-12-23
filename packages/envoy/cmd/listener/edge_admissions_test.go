package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

func TestAnEdgeRelayNeedsACurrentStoredBinding(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	registry := rig.harness.sessions
	const id = "ses_bound_relay"
	entry := session.SessionEntry{MachineID: "edge-a", Delivery: session.DeliveryConsumer, Projects: []string{"PRIV"}}
	entry.Edge = session.NewEdgeBinding("token-a", "person", time.Now().UnixMilli())
	ctx := t.Context()
	if _, revision, err := registry.ReserveRegistration(ctx, id, entry, func() error { return nil }, nil); err != nil || revision == 0 {
		t.Fatalf("bind the registration: revision=%d err=%v", revision, err)
	}
	if _, _, err := registry.PutWithin(ctx, id, entry, nil); err != nil {
		t.Fatal(err)
	}
	grant, err := newEdgeGrant("edge-a", metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	relays := &sessionRelays{sessions: registry, cfg: listenerDeliveryHandlerConfig{edge: grant}}
	frame := bus.SessionMessage{Subject: "notifications.dispatch.issue.PRIV.PRIV-1", Data: []byte(`{"topic":"notifications.dispatch.issue.PRIV.PRIV-1"}`)}
	if _, got := relays.edgeWithholds(id, frame); got.action != framePass {
		t.Fatalf("control: the stored binding must pass a project frame, got %+v", got)
	}
	if outcome, err := registry.DeleteIf(context.Background(), id, session.DeleteConditions{EdgeToken: entry.Edge.Token()}); err != nil || outcome != session.EntryDeleted {
		t.Fatalf("delete bound session: outcome=%v, err=%v", outcome, err)
	}
	if _, got := relays.edgeWithholds(id, frame); got.action != frameHold {
		t.Fatalf("after removal the old binding cannot pass a frame, got %+v (answer life %s)", got, agenttoken.AnswerLife)
	}
}
