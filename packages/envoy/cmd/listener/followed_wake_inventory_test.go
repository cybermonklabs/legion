package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

// TestNoPrivateStreamSubjectRaisesAFollowedWake tests a concrete subject under every private
// pattern, with earlier wildcard registrations and a public subject as the positive control.
func TestNoPrivateStreamSubjectRaisesAFollowedWake(t *testing.T) {
	t.Parallel()
	var subjects []string
	for _, pattern := range bus.PrivateStreamSubjects() {
		subject := strings.ReplaceAll(strings.TrimSuffix(pattern, ">"), "*", "ACME")
		if strings.HasSuffix(pattern, ">") {
			subject += "another-session"
		}
		subjects = append(subjects, subject)
	}
	assertOnlyPublicTopicWakesFollowers(t, subjects)
}

// TestAnEdgeListenerRaisesNoFollowedWake checks both the durable's pre-decode decision and
// delivery's edge guard when an owned row makes the message reach the fan-out anyway.
func TestAnEdgeListenerRaisesNoFollowedWake(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	putWakeFollower(t, harness, "ses_stopped_edge", followedTeamTopic, true)
	cfg := harness.config
	if needed, _ := durableNeedsDelivery(cfg, followedTeamTopic, 1); !needed {
		t.Error("shared durable does not need the subject that only the stopped row follows")
	}
	cfg.edge = &edgeGrant{}
	if needed, _ := durableNeedsDelivery(cfg, followedTeamTopic, 1); needed {
		t.Error("edge durable needs the subject that only the stopped row follows, want it skipped")
	}
	putWakeFollower(t, harness, "ses_owned_edge", followedTeamTopic, false)
	item := listenerTestEnvelope(followedTeamTopic, "edge-follower")
	ack, err := harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the followed message: %v", err)
	}
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	handFollowedMessage(t, harness.client, handler, ack.Sequence)
	if got := storedWakeCount(t, harness.client); got != 0 {
		t.Errorf("edge listener stored %d wake reports, want none", got)
	}
}

func TestADurableSkipsFollowedMessagesAfterTheIntervalsWakeIsStored(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	putWakeFollower(t, rig.harness, "ses_already_woken", followedTeamTopic, true)
	cfg := rig.harness.config
	now := time.Now().Truncate(followedWakeInterval)
	cfg.now = func() time.Time { return now }
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))

	first := rig.store(t, followedTeamTopic)
	handFollowedMessage(t, rig.harness.client, handler, first)
	if got := storedWakeCount(t, rig.harness.client); got != 1 {
		t.Fatalf("the stream holds %d wake reports after the first message, want one", got)
	}
	second := rig.store(t, followedTeamTopic)
	if needed, _ := durableNeedsDelivery(cfg, followedTeamTopic, second); needed {
		t.Error("the durable needs a second message after storing the wake in this interval")
	}
	now = now.Add(followedWakeInterval)
	third := rig.store(t, followedTeamTopic)
	if needed, _ := durableNeedsDelivery(cfg, followedTeamTopic, third); !needed {
		t.Error("the durable skips a message in the next interval before storing its wake")
	}
}

func TestADurableSkipsAPrivateSubjectFollowedByAStoppedRow(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	putWakeFollower(t, harness, "ses_stopped_private", "notifications.>", true)
	const private = "notifications.legion.ACME.controller"
	if len(harness.registry.MatchStopped(private)) != 1 {
		t.Fatalf("the stopped row does not follow %s", private)
	}
	if needed, _ := durableNeedsDelivery(harness.config, private, 1); needed {
		t.Errorf("the durable needs %s, want it skipped", private)
	}
	if needed, _ := durableNeedsDelivery(harness.config, followedTeamTopic, 1); !needed {
		t.Errorf("the durable skips %s, want a wake for the same follower", followedTeamTopic)
	}
}

// TestABurstOnOneSubjectPublishesOneFollowedWakeAnInterval counts core publishes separately
// from stored reports, so JetStream deduplication cannot hide repeated publishes.
func TestABurstOnOneSubjectPublishesOneFollowedWakeAnInterval(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const sessionID = "ses_burst_follower"
	putWakeFollower(t, harness, sessionID, followedTeamTopic, true)
	cfg := harness.config
	const interval = 5 * time.Minute
	start := time.Now().Truncate(interval)
	now := start.Add(time.Second)
	cfg.now = func() time.Time { return now }
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	conn := harness.client.Conn
	reports := subscribeWakes(t, conn)
	publish := func(n int) {
		t.Helper()
		item := listenerTestEnvelope(followedTeamTopic, fmt.Sprintf("burst-%d", n))
		ack, err := harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store burst message %d: %v", n, err)
		}
		handFollowedMessage(t, harness.client, handler, ack.Sequence)
	}
	for i := range 3 {
		publish(i)
	}
	check := func(bucket time.Time, stored int) {
		t.Helper()
		heard := heardFollowedWakes(t, conn, reports)
		requireFollowedWakes(t, heard, followedTeamTopic, sessionID)
		want := fmt.Sprintf("legion.wake.followed.%s.%s.%d", sessionID, followedTeamTopic, bucket.Unix())
		if heard[0].Key != want {
			t.Errorf("wake key = %q, want %q", heard[0].Key, want)
		}
		if got := storedWakeCount(t, harness.client); got != stored {
			t.Errorf("the stream holds %d wakes, want %d", got, stored)
		}
	}
	check(start, 1)
	now = start.Add(interval)
	publish(3)
	check(now, 2)
}

// TestAFollowedWakeTheStreamDidNotStoreSendsTheMessageBack runs the real durable against a
// listener grant that refuses wake publishes, then either gives the grant back or keeps it
// denied through the final delivery. An unparseable delivery count cannot request redelivery.
func TestAFollowedWakeTheStreamDidNotStoreSendsTheMessageBack(t *testing.T) {
	t.Parallel()
	const warn = "listener followed-topic wake not stored"
	for _, retry := range []bool{true, false} {
		name := "last delivery without the grant"
		if retry {
			name = "grant restored on redelivery"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.StartConfig(t, listenerGrant(bus.LegionWakeTopic), []string{"-js"}, false)
			client, err := bus.ConnectOwningStream([]string{asListenerUser(t, uri)}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect the listener's user: %v", err)
			}
			t.Cleanup(client.Close)
			harness := newListenerDeliveryHarnessOn(t, client)
			const sessionID = "ses_followed_grant"
			putWakeFollower(t, harness, sessionID, followedTeamTopic, true)
			cfg := harness.config
			handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
			seen := make(chan *natsgo.MsgMetadata, 2)
			item := listenerTestEnvelope(followedTeamTopic, "followed-grant")
			run := startEnvelopeDeliveryThrough(t, harness, func(msg *natsgo.Msg) {
				meta, err := msg.Metadata()
				if err != nil {
					t.Errorf("read followed delivery metadata: %v", err)
					return
				}
				if !retry && meta.NumDelivered < consumerMaxDeliver {
					if err := msg.Nak(); err != nil {
						t.Errorf("send back an early delivery: %v", err)
					}
					return
				}
				handler(msg)
				seen <- meta
			}, sessionID, item)
			first := testwait.Receive(t, "the handler to settle its first delivery", seen)
			if got := storedWakeCount(t, client); got != 0 {
				t.Errorf("the stream holds %d wake reports under the denied grant, want none", got)
			}
			if retry {
				info, err := client.JS().ConsumerInfo(bus.Stream, run.consumer)
				if err != nil {
					t.Fatalf("read the durable after the denied publish: %v", err)
				}
				if first.NumDelivered != 1 || info.NumAckPending != 1 {
					t.Fatalf("delivery %d left %d ack pending, want delivery 1 left pending for redelivery", first.NumDelivered, info.NumAckPending)
				}
				if err := server.Reload(t, listenerGrant()); err != nil {
					t.Fatalf("give the listener its wake grant: %v", err)
				}
				second := testwait.Receive(t, "the handler to settle the redelivery", seen)
				if second.NumDelivered != 2 || second.Sequence.Stream != first.Sequence.Stream {
					t.Errorf("redelivery = %+v, want the second delivery of stream seq %d", second, first.Sequence.Stream)
				}
				if got := storedWakeCount(t, client); got != 1 {
					t.Errorf("the stream holds %d wake reports after redelivery, want one", got)
				}
				if lines := harness.logs.Lines(warn); len(lines) != 0 {
					t.Errorf("terminal warnings below the last delivery = %v, want none", lines)
				}
			} else {
				lines := slices.Collect(strings.Lines(harness.logs.Lines(warn)))
				if first.NumDelivered != consumerMaxDeliver || len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) {
					t.Errorf("delivery %d logged %v, want one WARN at delivery %d", first.NumDelivered, lines, consumerMaxDeliver)
				}
			}
			awaitDurableState(t, client, run.consumer, 0, first.Sequence.Stream)
			if !retry {
				handler(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
				if lines := slices.Collect(strings.Lines(harness.logs.Lines(warn))); len(lines) != 2 || !strings.Contains(lines[1], `"level":"WARN"`) {
					t.Errorf("last delivery and delivery without metadata logged %v, want one WARN for each", lines)
				}
			}
		})
	}
}

// TestAFollowedWakeIsReportedInTheFormItsMessageIsStoredIn holds each followed-topic wake of a
// follower the listener reads no Legion project for to the form its message is stored in, whatever
// the view answers the message's project (reportFollowedWakes): a report names its topic, which can
// hold the project's issue key, so the report of a message stored in PRIV's private form is stored
// on PRIV's private form of the wake lane, and the report of a message stored in the public form on
// the public wake subject, its topic on a public subject already. While the view has had no answer,
// and so answers every project unknown, as once it answers PRIV private, a message stored in PRIV's
// private form wakes a stopped and a gone follower, whose records list PRIV, on PRIV's private form
// and on no public subject, and a public-form message of PRIV wakes the same followers on the
// public wake subject and on no private one; the durable needs each for the stopped row's wake. The
// team topic, of no project, is the control on the public wake subject for the same followers. The
// negative control is the lane taken from the view's answer for the project a public-form message's
// topic names: the public-form rows fail, their reports on PRIV's private form.
func TestAFollowedWakeIsReportedInTheFormItsMessageIsStoredIn(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const stopped, owned = "ses_stopped_private_form", "ses_owned_private_form"
	const project = "PRIV"
	putWakeFollower(t, harness, stopped, "notifications.>", true)
	storeFollowerRecord(t, harness.client.JS(), harness, stopped, "", project)
	unknown := harness.config
	unknown.privateProjects = newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	answered := harness.config
	answered.privateProjects = newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	data, err := privatebucket.Encode(privatebucket.NewProject(project, nil, nil, time.Now()), 1<<20)
	if err != nil {
		t.Fatalf("encode %s's value: %v", project, err)
	}
	list, err := privatebucket.Encode(privatebucket.NewKeyList([]string{project}), 1<<20)
	if err != nil {
		t.Fatalf("encode the key list naming %s: %v", project, err)
	}
	privateProjectsCopy{v: answered.privateProjects}.Apply(kvwatch.Entry{Key: project, Revision: 1, Value: data, Op: kvwatch.OpPut}, kvwatch.Read{})
	privateProjectsCopy{v: answered.privateProjects}.Apply(kvwatch.Entry{Key: privatebucket.KeyListKey, Revision: 2, Value: list, Op: kvwatch.OpPut}, kvwatch.Read{})
	// The view watches the copy the puts filled, the key and the key list that names it, confirmed
	// now, so it answers PRIV private.
	answered.privateProjects.mu.Lock()
	answered.privateProjects.state, answered.privateProjects.confirmedAt = privateProjectsWatched, answered.privateProjects.now()
	answered.privateProjects.mu.Unlock()
	requireViewAnswer(t, answered.privateProjects, project, projectPrivate, "once the put is confirmed")
	requireViewAnswer(t, unknown.privateProjects, project, projectUnknown, "on a view with no answer")

	views := []struct {
		answer string
		cfg    listenerDeliveryHandlerConfig
	}{{"unknown", unknown}, {"private", answered}}
	// Each answer's two messages, one stored in PRIV's private form and one in the public form,
	// name issues of their own, so no report of one is the memo's or the stream's duplicate of
	// another's.
	subjects := func(view int) []string {
		issue := func(n int) string {
			return fmt.Sprintf("notifications.dispatch.issue.%s.%s-%d.comment.created", project, project, n)
		}
		return []string{contracts.PrivateSubject(project, issue(2*view+1)), issue(2*view + 2)}
	}
	for i, view := range views {
		for _, subject := range subjects(i) {
			if needed, _ := durableNeedsDelivery(view.cfg, subject, 1); !needed {
				t.Errorf("the durable skips %s while the view answers %s %s, want a wake for the stopped row", subject, project, view.answer)
			}
		}
	}
	if needed, _ := durableNeedsDelivery(unknown, followedTeamTopic, 1); !needed {
		t.Errorf("the durable skips %s, want a wake for the same stopped row", followedTeamTopic)
	}

	putWakeFollower(t, harness, owned, "notifications.>", false)
	storeFollowerRecord(t, harness.client.JS(), harness, owned, "", project)
	conn := harness.client.Conn
	publicWakes := subscribeWakes(t, conn)
	privateWakes, err := conn.SubscribeSync(contracts.PrivateSubject(project, bus.LegionWakeTopic))
	if err != nil {
		t.Fatalf("subscribe to %s's wake lane: %v", project, err)
	}
	t.Cleanup(func() { _ = privateWakes.Unsubscribe() })
	hand := func(handler natsgo.MsgHandler, subject string) {
		t.Helper()
		item := listenerTestEnvelope(contracts.PublicForm(subject), subject)
		item.Payload = `{}`
		ack, err := harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		handFollowedMessage(t, harness.client, handler, ack.Sequence)
	}
	for i, view := range views {
		handler := durableTestHandler(t, wireTestRoleForwarder(t, view.cfg))
		for _, subject := range subjects(i) {
			hand(handler, subject)
			lane, other := privateWakes, publicWakes
			if _, _, private := contracts.SplitPrivate(subject); !private {
				lane, other = publicWakes, privateWakes
			}
			requireFollowedWakes(t, heardFollowedWakes(t, conn, lane), contracts.PublicForm(subject), stopped, owned)
			if heard := heardFollowedWakes(t, conn, other); len(heard) != 0 {
				t.Fatalf("the message stored on %s while the view answers %s %s raised followed-topic wakes on the other form's lane: %+v", subject, project, view.answer, heard)
			}
		}
	}
	hand(durableTestHandler(t, wireTestRoleForwarder(t, unknown)), followedTeamTopic)
	requireFollowedWakes(t, heardFollowedWakes(t, conn, publicWakes), followedTeamTopic, stopped, owned)
}
