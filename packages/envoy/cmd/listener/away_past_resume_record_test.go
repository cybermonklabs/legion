package main

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A released session that returns after its resume record expires still receives what the stream
// holds on its kept topics. A new subscriber to the same topic receives only new messages.
func TestASessionAwayPastItsResumeRecordIsHandedWhatTheStreamKeptOnItsKeptTopics(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const (
		id      = "ses_away_past_resume"
		fresh   = "ses_first_time_follower"
		widgets = "notifications.github.acme.widgets.pr.3370.>"
		tools   = "notifications.github.acme.tools.pr.205.>"
	)
	agent := contracts.LegacyAgentSubject(id)
	register := func(id, instance string, topics ...string) {
		t.Helper()
		rig.register(t, id, map[string]any{
			"client_instance_id": instance,
			"topics":             topics,
			"delivery":           map[string]any{"consumer": true, "epoch": instance},
		})
	}
	register(id, "process-1", agent, widgets, tools)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, id)
	rig.deregister(t, id, fmt.Sprintf("?if_not_registered_after=%d", time.Now().Add(time.Second).UnixMilli()))
	rig.awaitNoConsumer(t, id)
	rig.deps.consumers.deletes.Wait()

	reapAt := time.Now().Add(store.InterestReapAllowance(store.InterestReapGrace) + time.Minute)
	reaper, err := store.Open(t.Context(), rig.harness.client.Conn, store.WithReplicas(1), store.WithClock(func() time.Time { return reapAt }))
	if err != nil {
		t.Fatalf("open a second listener's interest registry: %v", err)
	}
	t.Cleanup(reaper.StopWatch)
	waitForRegistry(t, reaper)
	testwait.Eventually(t, "the reaping listener to hold the released session's row", func() bool {
		_, cached := reaper.Cached(id)
		return cached
	})
	if _, err := reaper.Reap(func(id string) (bool, error) { return sessionMayBeLive(clock.Real(), rig.harness.sessions, id) }, store.InterestReapGrace); err != nil {
		t.Fatalf("reap interests: %v", err)
	}
	stopped := testwait.Until(t, "the serving listener to see the reaper's write", func() (bool, bool) {
		row, cached := rig.harness.registry.Cached(id)
		return cached, !cached || row.MachineID == ""
	})

	js := rig.harness.client.JS()
	resume := bus.SessionResumeSubject(id)
	if _, err := js.GetLastMsg(bus.Stream, resume); err != nil {
		t.Fatalf("read the resume record written at release: %v", err)
	}
	if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: resume}); err != nil {
		t.Fatalf("purge the expired resume record: %v", err)
	}

	ctx := testwait.Context(t)
	requireNext := func(id string, want uint64) {
		t.Helper()
		pull, err := rig.consumers.Pull(ctx, id)
		if err != nil {
			t.Fatalf("pull the consumer of %s: %v", id, err)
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

	kept := rig.store(t, "notifications.github.acme.widgets.pr.3370.review")
	register(id, "process-2", agent)
	if start := rig.startSeq(t, id); start != kept {
		t.Fatalf("the returning consumer starts at %d; want %d, the stream's first retained sequence on its kept topic (the stream's end is %d)", start, kept, kept+1)
	}
	if !stopped {
		t.Fatal("the reaper deleted the released session's row instead of stopping it")
	}
	requireNext(id, kept)

	register(fresh, "process-1", contracts.LegacyAgentSubject(fresh), widgets)
	if start := rig.startSeq(t, fresh); start != kept+1 {
		t.Fatalf("the first-time consumer starts at %d; want %d, after the message stored before it subscribed", start, kept+1)
	}
	// The first delivery must be the message stored after registration, not the older one.
	marker := rig.store(t, "notifications.github.acme.widgets.pr.3370.comment")
	requireNext(fresh, marker)
}
