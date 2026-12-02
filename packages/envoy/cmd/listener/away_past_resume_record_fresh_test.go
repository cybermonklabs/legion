package main

import (
	"context"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fresh mode's twin of TestASessionAwayPastItsResumeRecordIsHandedWhatTheStreamKeptOnItsKeptTopics.
// A session released before the cutover, whose row the reaper stopped and whose resume record
// expired, holds no consumer for the cutover to convert, so it comes back to a listener in the
// fresh mode with no selection record, and its first create runs the first-create rule
// (bus.SessionConsumers.EnsureAfterStop): it still receives what the stream holds on its kept
// topics, and a first-time follower of the same topic receives only new messages. The cutover's
// boundary is the stream's next sequence once the kept message is stored, so it lowers neither
// start. Before this row the fresh mode lost the stopped case: the returning consumer started at
// its first own message, the sequence after the kept one.
func TestAFreshModeSessionAwayPastItsResumeRecordIsHandedWhatTheStreamKeptOnItsKeptTopics(t *testing.T) {
	t.Parallel()
	const (
		id       = "ses_fresh_away_past_resume"
		follower = "ses_fresh_first_time_follower"
		widgets  = "notifications.github.acme.widgets.pr.3370.>"
		tools    = "notifications.github.acme.tools.pr.205.>"
	)
	agent := contracts.LegacyAgentSubject(id)

	// Before the cutover: the session is released and stopped by a listener in the fixed mode.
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
	if _, err := consumernames.CreateSessionBucket(context.Background(), before.harness.client.Conn, 1,
		consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: kept + 1}); err != nil {
		t.Fatalf("create the selection bucket at the cutover: %v", err)
	}

	// After the cutover: a listener in the fresh mode on the same server.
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
		pull, err := rig.consumers.Pull(ctx, id, record.Current)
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
	// The first delivery must be the message stored after registration, not the older one.
	marker := rig.store(t, "notifications.github.acme.widgets.pr.3370.comment")
	requireNext(follower, marker)
}
