package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

func TestAFreshModeSessionAwayPastItsResumeRecordIsHandedWhatTheStreamKeptOnItsKeptTopics(t *testing.T) {
	t.Parallel()
	const (
		id       = "ses_fresh_away_past_resume"
		follower = "ses_fresh_first_time_follower"
		widgets  = "notifications.github.acme.widgets.pr.3370.>"
		tools    = "notifications.github.acme.tools.pr.205.>"
	)
	agent := contracts.LegacyAgentSubject(id)

	before := newSessionConsumerRig(t)
	releaseFollowedSession(t, before, id, widgets, tools)
	reapFollowedSession(t, before, id)
	_, stopped := before.harness.registry.Cached(id)
	js := before.harness.client.JS()
	resume := bus.SessionResumeSubject(id)
	if _, err := js.GetLastMsg(bus.Stream, resume); err != nil {
		t.Fatalf("read the resume record written at release: %v", err)
	}
	if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: resume}); err != nil {
		t.Fatalf("purge the expired resume record: %v", err)
	}
	kept := before.store(t, "notifications.github.acme.widgets.pr.3370.review")
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), before.harness.client.Conn, bustest.ConnRequester{Conn: before.harness.client.Conn}, 1,
		consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: kept + 1}); err != nil {
		t.Fatalf("create the selection bucket at the cutover: %v", err)
	}

	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatalf("connect the listener in the fresh mode: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigWithConnections(t, client, url, url, []bus.ConnectOption{bus.WithConsumerNames(consumernames.ModeFresh)}, nil)
	if !rig.deps.consumers.consumers.Fresh() {
		t.Fatal("the session-consumer connection did not take the listener client's fresh mode")
	}
	register := func(id, instance string, topics ...string) {
		t.Helper()
		rig.register(t, id, map[string]any{
			"client_instance_id": instance,
			"topics":             topics,
			"delivery":           map[string]any{"consumer": true, "epoch": instance},
		})
	}
	ctx := testwait.Context(t)
	requireNext := func(id string, want uint64) {
		t.Helper()
		record, _ := freshSessionRecord(t, client.Conn, id)
		pull, err := rig.consumers.Pull(ctx, id, record.Current, nil)
		if err != nil {
			t.Fatalf("pull the consumer %s of %s: %v", record.Current, id, err)
		}
		defer pull.Stop()
		msg, err := pull.Next(ctx)
		if err != nil || msg.StreamSeq != want {
			t.Fatalf("the consumer of %s handed over seq %d, %v; want seq %d", id, msg.StreamSeq, err, want)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", want, err)
		}
	}

	register(id, "process-2", agent)
	if start := rig.startSeq(t, id); start != kept {
		t.Fatalf("the returning consumer starts at %d; want %d, the stream's first retained sequence on its kept topic (the stream's end is %d)", start, kept, kept+1)
	}
	if !stopped {
		t.Fatal("the reaper deleted the released session's row instead of stopping it")
	}
	requireNext(id, kept)

	register(follower, "process-1", contracts.LegacyAgentSubject(follower), widgets)
	if start := rig.startSeq(t, follower); start != kept+1 {
		t.Fatalf("the first-time consumer starts at %d; want %d, after the message stored before it subscribed", start, kept+1)
	}
	marker := rig.store(t, "notifications.github.acme.widgets.pr.3370.comment")
	requireNext(follower, marker)
}
