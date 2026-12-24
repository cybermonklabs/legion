package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

func countRecipientsOf(t *testing.T, d *listenerDeps, subject string) *int {
	t.Helper()
	recipients, _ := recipientCounts(t.Context(), d, subject, lostLaneSender, d.client.PublishTakesJetStream(t.Context(), subject))
	return recipients
}

func TestTheCountAndTheFilterJudgeAStoredTopicByOneRule(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_judged_topics"
	victimOld := contracts.LegacyAgentSubject("ses_judged_victim")
	const victimNew = "notifications.agent.PRIV.ses_judged_victim"
	const team = "notifications.team.judged-squad"
	exception := bus.ExceptionTopicPrefix + team
	const (
		pairFoo     = "notifications.envoy.exceptions.foo.*"
		pairBar     = "notifications.envoy.exceptions.*.bar"
		pairSubject = "notifications.envoy.exceptions.foo.bar"
		pairMerge   = "notifications.envoy.exceptions.>"
	)
	for _, row := range []struct {
		name     string
		topics   []string
		subject  string
		held     bool
		narrowed bool
		merge    string
		want     int
	}{
		{"a controller lane whose role the session does not hold", []string{lostLane}, lostLane, false, false, "", 0},
		{"another session's inbox in the old form", []string{victimOld}, victimOld, false, false, "", 0},
		{"another session's inbox in the new form", []string{victimNew}, victimNew, false, false, "", 0},
		{"a failed-delivery exception lane", []string{exception}, exception, false, false, "", 0},
		{"a wildcard reaching a private stream subject", []string{"notifications.>"}, team, false, false, "", 0},
		{"a topic that does not begin with notifications.", []string{"*.team.>"}, team, false, false, "", 0},
		{"a topic the deployed stream does not capture", []string{team}, team, false, true, "", 1},
		{"a wildcard the deployed stream does not capture", []string{"notifications.team.*"}, team, false, true, "", 1},
		{"a pair of wildcards the filter merges into another session's subjects", []string{pairFoo, pairBar}, pairSubject, false, false, pairMerge, 0},
		{"control: the lane of the role the session holds", []string{lostLane}, lostLane, true, false, "", 1},
		{"control: a team topic", []string{team}, team, false, false, "", 1},
	} {
		for _, store := range []string{"interest row", "known-session record"} {
			t.Run(row.name+", in its "+store, func(t *testing.T) {
				url := testnats.URL(t)
				client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), bus.WithStreamSubjectsRefresh(100*time.Millisecond))
				if err != nil {
					t.Fatalf("connect the listener: %v", err)
				}
				t.Cleanup(client.Close)
				rig := newKnownSessionRigOn(t, client, url)
				waitForRegistry(t, rig.harness.registry)
				if row.held {
					claimRoles(t, rig.harness.registry, sessionID, lostLaneRole)
				}
				if store == "interest row" {
					storeRawRow(t, rig.harness.registry, rig.harness.client, sessionID, row.topics...)
				} else {
					if row.held {
						interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
						if err != nil {
							t.Fatalf("open the interest bucket: %v", err)
						}
						if err := interests.Delete(sessionID); err != nil {
							t.Fatalf("delete the interest row the claim wrote for %s: %v", sessionID, err)
						}
						waitFor(t, "the registry to drop the interest row the claim wrote for "+sessionID, func() bool {
							_, followed := rig.harness.registry.Cached(sessionID)
							return !followed
						})
					}
					if err := rig.known.RecordWithin(t.Context(), session.KnownSession{SessionID: sessionID, Topics: row.topics}, session.SessionEntry{}, nil); err != nil {
						t.Fatalf("write %s's known-session record naming %v: %v", sessionID, row.topics, err)
					}
					waitFor(t, "the known-session store to hold "+sessionID+"'s record", func() bool {
						record, ok := rig.known.Get(sessionID)
						return ok && !slices.ContainsFunc(row.topics, func(topic string) bool { return !slices.Contains(record.Topics, topic) })
					})
				}
				if row.narrowed {
					conn := testnats.Connect(t, url)
					t.Cleanup(conn.Close)
					js, err := conn.JetStream(testnats.MaxWait(t))
					if err != nil {
						t.Fatalf("open JetStream: %v", err)
					}
					bustest.NarrowStream(t, js, func(subject string) bool { return subject != "notifications.team.>" })
					bustest.AwaitDeployedCapture(t, client, row.subject, false)
					for _, topic := range row.topics {
						if client.DeployedStreamCaptures(topic) {
							t.Fatalf("UNKNOWN: the narrowed stream still captures %s as the listener's client read it", topic)
						}
					}
				} else if row.want == 1 && !client.DeployedStreamCaptures(row.subject) {
					t.Fatalf("UNKNOWN: the deployed stream does not capture %s in a row that does not narrow it", row.subject)
				}
				if row.merge != "" {
					for _, topic := range row.topics {
						if bus.ReachesPrivateStreamSubject(sessionID, topic, nil) {
							t.Fatalf("UNKNOWN: %s reaches a private stream subject by itself, so the row is no merge", topic)
						}
					}
					if got := bus.SessionConsumerFilters(row.topics); !slices.Equal(got, []string{row.merge}) || !bus.ReachesPrivateStreamSubject(sessionID, row.merge, nil) {
						t.Fatalf("UNKNOWN: %v reduce to %v, want %s alone, which reaches another session's subjects", row.topics, got, row.merge)
					}
				}
				filter, err := rig.deps.consumers.storedRowFilter(t.Context(), rig.harness.registry, sessionID, row.topics)
				if err != nil {
					t.Fatalf("build the filter of %s from %v: %v", sessionID, row.topics, err)
				}
				if delivers := slices.ContainsFunc(filter, func(subject string) bool { return bus.SubjectContains(subject, row.subject) }); delivers != (row.want == 1) {
					t.Fatalf("UNKNOWN: the filter built from %v is %v, which delivers %s: %t, against the row's want of %d recipients", row.topics, filter, row.subject, delivers, row.want)
				}
				recipients := countRecipientsOf(t, rig.deps, row.subject)
				if row.merge != "" {
					recipients, _ = recipientCounts(t.Context(), rig.deps, row.subject, lostLaneSender, true)
				}
				if recipients == nil || *recipients != row.want {
					t.Fatalf("a publish on %s counts %v recipients with %s's %s naming %v, want %d: the filter built from those topics is %v", row.subject, countOrNone(recipients), sessionID, store, row.topics, row.want, filter)
				}
			})
		}
	}
}

func TestAPublishOnATopicNoStreamSubjectCapturesLeavesBothCountsOut(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_uncaptured_follower"
		topic     = "notifications.lxspec.probe.counted"
	)
	rig := newKnownSessionRig(t)
	waitForRegistry(t, rig.harness.registry)
	if rig.deps.client.DeployedStreamCaptures(topic) {
		t.Fatalf("UNKNOWN: the deployed stream captures %s; the row needs a topic no stream subject captures", topic)
	}
	storeRawRow(t, rig.harness.registry, rig.harness.client, sessionID, topic)
	if err := rig.known.RecordWithin(t.Context(), session.KnownSession{SessionID: sessionID, Topics: []string{topic}}, session.SessionEntry{}, nil); err != nil {
		t.Fatalf("write %s's known-session record naming %s: %v", sessionID, topic, err)
	}
	waitFor(t, "the known-session store to hold "+sessionID+"'s record", func() bool {
		record, ok := rig.known.Get(sessionID)
		return ok && slices.Contains(record.Topics, topic)
	})
	filter, err := rig.deps.consumers.storedRowFilter(t.Context(), rig.harness.registry, sessionID, []string{topic})
	if err != nil {
		t.Fatalf("build the filter of %s from %s: %v", sessionID, topic, err)
	}
	if !slices.Contains(filter, topic) {
		t.Fatalf("UNKNOWN: the filter built from %s is %v, which does not hold it; the row needs a consumer filter that follows a topic no stream captures", topic, filter)
	}
	jetStream := rig.deps.client.PublishTakesJetStream(t.Context(), topic)
	if jetStream {
		t.Fatalf("UNKNOWN: the send's transport for %s is JetStream; the row needs a decision of core NATS", topic)
	}
	if recipients, connected := recipientCounts(t.Context(), rig.deps, topic, lostLaneSender, jetStream); recipients != nil || connected != nil {
		t.Fatalf("a publish on %s, which the send takes over core NATS, counts %v recipients and %v connected with %s's interest row and known-session record naming it, want both left out: whether a stream stores the message is unknown, and the filter built from that row is %v", topic, countOrNone(recipients), countOrNone(connected), sessionID, filter)
	}
}

func countOrNone(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

func retireStreamSubject(t *testing.T, js natsgo.JetStreamContext, subject string) {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := info.Config
	config.Subjects = slices.DeleteFunc(slices.Clone(config.Subjects), func(kept string) bool { return kept == subject })
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("retire %s: %v", subject, err)
	}
}

func transportRowClient(t *testing.T, dial string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{dial}, heldClient(t, append([]bus.ConnectOption{bus.WithReplicas(1),
		bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestAPublishCountsItsRecipientsByTheTransportItsSendTakes(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_transport_follower"
		topic     = "notifications.x.counted"
	)
	if bus.StreamCaptures(topic) {
		t.Fatalf("UNKNOWN: this build compiles a subject capturing %s; the row needs a topic only %s captures", topic, rollNewerSubject)
	}
	url := testnats.URL(t)
	client := transportRowClient(t, url)
	rig := newKnownSessionRigOn(t, client, url)
	waitForRegistry(t, rig.harness.registry)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	storeRawRow(t, rig.harness.registry, client, sessionID, topic)
	if err := rig.known.RecordWithin(t.Context(), session.KnownSession{SessionID: sessionID, Topics: []string{topic}}, session.SessionEntry{}, nil); err != nil {
		t.Fatalf("write %s's known-session record naming %s: %v", sessionID, topic, err)
	}
	waitFor(t, "the known-session store to hold "+sessionID+"'s record", func() bool {
		record, ok := rig.known.Get(sessionID)
		return ok && slices.Contains(record.Topics, topic)
	})
	filter, err := rig.deps.consumers.storedRowFilter(t.Context(), rig.harness.registry, sessionID, []string{topic})
	if err != nil {
		t.Fatalf("build the filter of %s from %s: %v", sessionID, topic, err)
	}
	if !slices.Contains(filter, topic) {
		t.Fatalf("UNKNOWN: the filter built from %s is %v, which does not hold it; the row needs a session whose consumer filters on the topic", topic, filter)
	}

	ctx := t.Context()
	jetStream := client.PublishTakesJetStream(ctx, topic)
	if jetStream {
		t.Fatalf("UNKNOWN: the send's transport for %s is JetStream before any stream subject captures it; the row needs a decision of core NATS", topic)
	}
	addStreamSubject(t, js, rollNewerSubject)
	if client.AskDeployedSubjects().Uncaptured(ctx, topic) || client.UsesCoreTransport(topic) {
		t.Fatalf("UNKNOWN: a read of the subjects after %s was added leaves %s uncaptured; the row needs subjects that capture it at the count", rollNewerSubject, topic)
	}
	retireStreamSubject(t, js, rollNewerSubject)

	if recipients, connected := recipientCounts(ctx, rig.deps, topic, lostLaneSender, jetStream); recipients != nil || connected != nil {
		t.Fatalf("a publish on %s whose send takes core NATS, decided before a read of the subjects captured the topic, counts %v recipients and %v connected with %s following it, want both left out: the count did not take the send's decision",
			topic, countOrNone(recipients), countOrNone(connected), sessionID)
	}
	ack, err := client.PublishAckOn(ctx, listenerTestEnvelope(topic, "transport-decided-once"), jetStream)
	if err != nil || ack != (bus.StoredAck{}) {
		t.Fatalf("the send on the transport decided, core NATS, answered %+v, %v; want no acknowledgement and no error", ack, err)
	}
	if _, err := js.GetLastMsg(bus.Stream, topic); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the stream's last message on %s after the send = %v, want none: the row needs a message no stream stores", topic, err)
	}
}

func TestThePublishRouteCountsAndSendsOnItsOneDecisionOfTheTransport(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_route_transport_follower"
	const topic = "notifications.x.route-counted"
	if bus.StreamCaptures(topic) {
		t.Fatalf("UNKNOWN: this build compiles a subject capturing %s; the row needs a topic only %s captures", topic, rollNewerSubject)
	}
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	var (
		client     *bus.Client
		decided    atomic.Bool
		jetStream  bool
		routeReads int
		captured   bool
	)
	between := func(decidedTopic string, decision bool) {
		if decidedTopic != topic || !decided.CompareAndSwap(false, true) {
			return
		}
		jetStream = decision
		routeReads = relay.Sent()
		addStreamSubject(t, js, rollNewerSubject)
		captured = !client.AskDeployedSubjects().Uncaptured(t.Context(), topic) && !client.UsesCoreTransport(topic)
		retireStreamSubject(t, js, rollNewerSubject)
	}
	client = transportRowClient(t, relay.URL(), bus.WithAfterPublishTransport(between))
	rig := newKnownSessionRigOn(t, client, url)
	rig.stillClock()
	waitForRegistry(t, rig.harness.registry)
	storeRawRow(t, rig.harness.registry, client, sessionID, topic)
	if err := rig.known.RecordWithin(t.Context(), session.KnownSession{SessionID: sessionID, Topics: []string{topic}}, session.SessionEntry{}, nil); err != nil {
		t.Fatalf("write %s's known-session record naming %s: %v", sessionID, topic, err)
	}
	waitFor(t, "the known-session store to hold "+sessionID+"'s record", func() bool {
		record, ok := rig.known.Get(sessionID)
		return ok && slices.Contains(record.Topics, topic)
	})
	if client.DeployedStreamCaptures(topic) {
		t.Fatalf("UNKNOWN: the listener judges %s captured before the publish; the row needs subjects that leave it uncaptured", topic)
	}

	relay.Misdirect(0, 1, "$JS.API.STREAM.INFO."+bus.Stream+"_MISDIRECTED")
	answer := publishOn(rig.mux, topic)
	switch {
	case !decided.Load():
		t.Fatalf("UNKNOWN: the publish route answered %d %s and never decided the transport of %s", answer.Code, answer.Body.String(), topic)
	case routeReads != 1:
		t.Fatalf("UNKNOWN: the route sent %d reads of the subjects before it decided the transport of %s; the row needs the one the relay fails", routeReads, topic)
	case jetStream:
		t.Fatalf("UNKNOWN: the route's decision for %s was JetStream; the row needs a decision of core NATS, which its failed read of the subjects leaves", topic)
	case !captured:
		t.Fatalf("UNKNOWN: a read of the subjects after %s was added left %s uncaptured; the row needs subjects that capture it between the decision and the send", rollNewerSubject, topic)
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("the publish on %s, decided core NATS before a read of the subjects captured it, was answered %d %s, want 200: the send did not take the route's decision", topic, answer.Code, answer.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the publish's answer %s: %v", answer.Body.String(), err)
	}
	if recipients, connected := body["recipients"], body["recipients_connected"]; recipients != nil || connected != nil {
		t.Fatalf("the publish on %s, whose send takes core NATS, answered recipients %s and recipients_connected %s with %s following it, want both left out: the count did not take the route's decision",
			topic, recipients, connected, sessionID)
	}
	if _, err := js.GetLastMsg(bus.Stream, topic); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the stream's last message on %s after the publish = %v, want none: the send did not go over core NATS", topic, err)
	}
}
