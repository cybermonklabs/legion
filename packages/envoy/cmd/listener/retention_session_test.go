package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stopped session has no consumer. On an interest stream the retention durable keeps both its
// inbox and its followed events, and the session gets them when it resumes. The controls show the
// durable is what keeps them: under limits retention both stay with no durable to keep them; under
// interest retention a durable over the addressed lanes alone keeps the inbox message and loses the
// followed one, and with no durable both are lost.
func TestInterestRetentionResumesStoppedSession(t *testing.T) {
	t.Parallel()
	addressedOnly := bus.RetentionDurableConfig()
	addressedOnly.FilterSubjects = []string{
		"notifications.agent.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
	}
	for _, row := range []struct {
		name     string
		interest bool
		durable  func(*testing.T, nats.JetStreamContext)
		followed bool
		inbox    bool
	}{
		{name: "interest with the retention durable", interest: true, followed: true, inbox: true},
		{name: "control: limits", followed: true, inbox: true},
		{name: "control: interest with a durable over the addressed lanes alone", interest: true, inbox: true,
			durable: func(t *testing.T, js nats.JetStreamContext) {
				deleteRetentionDurable(t, js)
				if _, err := js.AddConsumer(bus.Stream, &addressedOnly); err != nil {
					t.Fatalf("create the addressed-lanes durable: %v", err)
				}
			}},
		{name: "control: interest with no durable", interest: true, durable: deleteRetentionDurable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1), bus.WithInterestRetention(row.interest))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			client.HoldRetention()
			want := nats.LimitsPolicy
			if row.interest {
				want = nats.InterestPolicy
			}
			info, err := client.JS().StreamInfo(bus.Stream)
			if err != nil || info.Config.Retention != want {
				t.Fatalf("stream retention after the start: info %v, error %v; want %s", info, err, want)
			}
			if _, err := client.JS().ConsumerInfo(bus.Stream, bus.RetentionDurable); err != nil {
				t.Fatalf("the retention durable %s: %v", bus.RetentionDurable, err)
			}
			if row.durable != nil {
				row.durable(t, client.JS())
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
			pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer pull.Stop()
			var expected []uint64
			if row.followed {
				expected = append(expected, followed)
			}
			if row.inbox {
				expected = append(expected, addressed)
			}
			for _, seq := range expected {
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
			// Nothing more arrives: a control that lost a message loses it for good.
			quiet, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if msg, err := pull.Next(quiet); err == nil {
				t.Fatalf("resumed session got sequence %d; want no message past %v", msg.StreamSeq, expected)
			} else if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the quiet read after the expected messages: %v", err)
			}
		})
	}
}

// deleteRetentionDurable deletes this build's retention durable, as a control.
func deleteRetentionDurable(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	if err := js.DeleteConsumer(bus.Stream, bus.RetentionDurable); err != nil {
		t.Fatalf("delete the retention durable: %v", err)
	}
}
