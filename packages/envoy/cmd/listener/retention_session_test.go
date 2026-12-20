package main

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stopped session has no consumer. On an interest stream the retention durable keeps both its
// inbox and its followed events, and the session gets them when it resumes.
func TestInterestRetentionResumesStoppedSession(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1), bus.WithInterestRetention(true))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil || info.Config.Retention != nats.InterestPolicy {
		t.Fatalf("stream retention after the start: info %v, error %v; want interest", info, err)
	}
	if _, err := client.JS().ConsumerInfo(bus.Stream, bus.RetentionDurable); err != nil {
		t.Fatalf("the retention durable %s: %v", bus.RetentionDurable, err)
	}
	rig := newSessionConsumerRigOn(t, client, url)
	const sessionID = "ses_interest_resume"
	const topic = "notifications.github.example.repo.pr.7.>"
	releaseFollowedSession(t, rig, sessionID, topic)
	reapFollowedSession(t, rig, sessionID)
	followed := rig.store(t, "notifications.github.example.repo.pr.7.review")
	addressed := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	registerFollowedSession(t, rig, sessionID, "process-2", contracts.LegacyAgentSubject(sessionID))
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID))
	if err != nil {
		t.Fatal(err)
	}
	defer pull.Stop()
	for _, seq := range []uint64{followed, addressed} {
		msg, err := pull.Next(ctx)
		if err != nil {
			t.Fatalf("resumed session did not receive sequence %d: %v", seq, err)
		}
		if msg.StreamSeq != seq {
			t.Fatalf("resumed session got sequence %d; want %d", msg.StreamSeq, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
}
