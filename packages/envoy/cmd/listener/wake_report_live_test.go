//go:build natslive

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// Every wake report the listener publishes is a listenerwire.WakeReport, the one shape the Legion
// daemon decodes and fan-out publishes too, and its payload is the same text the listener wrote
// before that shape was shared: each kind's fields in the order kind, role, session, topic, at, then
// kept where the listener stored the copy before it reported (the sweep's), and no service. Each
// report is raised on the path the listener raises it on: a role send's report through the
// reporter, the sweep's keyed role report, an agent send's report through the reporter and the
// agent delivery's own, a followed-topic report stored under its key as a delivery stores it, and
// the liveness report at the listener's start.
func TestTheListenerPublishesItsWakeReportsAsTheSharedType(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	url := client.Conn.ConnectedUrl()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	subscription, err := conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	const (
		sentRole    = "legion-legion-legion-208-implementer"
		sweptRole   = "legion-legion-legion-209-reviewer"
		sentAgent   = "session-sent"
		delivered   = "session-delivered"
		follower    = "session-follower"
		followTopic = "notifications.team.example"
	)
	// The text each report's payload held as the listener wrote it before the shape was shared,
	// with its at in place of %d.
	texts := map[string]string{
		listenerwire.WakeKindRoleMessage + " " + sentRole:   `{"kind":"role_message","role":"` + sentRole + `","at":%d}`,
		listenerwire.WakeKindRoleMessage + " " + sweptRole:  `{"kind":"role_message","role":"` + sweptRole + `","at":%d,"kept":true}`,
		listenerwire.WakeKindAgentMessage + " " + sentAgent: `{"kind":"agent_message","session":"` + sentAgent + `","at":%d}`,
		listenerwire.WakeKindAgentMessage + " " + delivered: `{"kind":"agent_message","session":"` + delivered + `","at":%d}`,
		listenerwire.WakeKindFollowedTopic + " " + follower: `{"kind":"followed_topic","session":"` + follower + `","topic":"` + followTopic + `","at":%d}`,
		listenerwire.WakeKindListenerReady + " ":            `{"kind":"listener_ready","at":%d}`,
	}
	for _, sessionID := range []string{sentAgent, delivered, follower} {
		rig.agentOf(t, sessionID, wakeRowProject)
	}

	reporting, stopReporting := context.WithCancel(context.Background())
	t.Cleanup(stopReporting)
	reporter := newWakeReporter(reporting, client)
	reporter.clock = heldToTheGiveUp(t)
	rig.deps.wakes = reporter
	logger := logging.New("test")
	now := time.Now()
	reportRoleWake(rig.deps, logger, sentRole, false)
	publishSweptRoleWake(reporting, heldToTheGiveUp(t), client, logger, rig.deps.wakesWithoutProject, sweptRole, now)
	reportAgentWake(rig.deps, logger, sentAgent, bus.MsgIDKey(contracts.Envelope{DedupeKey: "sent-message"}), legionEntryRead{})
	deliveredProject := agentWakeProject(reporting, heldToTheGiveUp(t), rig.deps.handoff, delivered, legionEntryRead{})
	if err := storeAgentWake(heldToTheGiveUp(t), client, logger, delivered,
		bus.MsgIDKey(contracts.Envelope{DedupeKey: "delivered-message"}), deliveredProject); err != nil {
		t.Fatalf("store the agent delivery's report: %v", err)
	}
	followerProject := agentWakeProject(reporting, heldToTheGiveUp(t), rig.deps.handoff, follower, legionEntryRead{})
	if err := storeKeyedWake(reporting, heldToTheGiveUp(t), client, logger,
		wakeReport{Kind: wakeKindFollowed, Session: follower, Topic: followTopic, At: now.UnixMilli()},
		followedWakeID(follower, followTopic, now), followerProject); err != nil {
		t.Fatalf("store the followed-topic report: %v", err)
	}
	startListenerReadyReports(reporting, client, logger, time.Hour)

	for len(texts) > 0 {
		message, err := subscription.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("a report never reached %s; still owed %v: %v", bus.LegionWakeTopic, texts, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode a report's envelope: %v", err)
		}
		decoder := json.NewDecoder(strings.NewReader(item.Payload))
		decoder.DisallowUnknownFields()
		var report listenerwire.WakeReport
		if err := decoder.Decode(&report); err != nil {
			t.Fatalf("the payload %s is no listenerwire.WakeReport: %v", item.Payload, err)
		}
		key := report.Kind + " " + report.Role + report.Session
		text, owed := texts[key]
		if !owed {
			t.Fatalf("a report %s that the row raised once or not at all", item.Payload)
		}
		delete(texts, key)
		if want := fmt.Sprintf(text, report.At); item.Payload != want {
			t.Errorf("the %s report's payload is\n%s\nwant the text the listener wrote before\n%s", key, item.Payload, want)
		}
		if report.Service != "" || item.IssuedAt != report.At {
			t.Errorf("the %s report names service %q and issued_at %d for at %d, want no service and its own at", key, report.Service, item.IssuedAt, report.At)
		}
	}
}
