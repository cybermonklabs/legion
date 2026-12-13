package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	followedKindOnWire = "followed_topic"
	followedTeamTopic  = "notifications.team.wake-control"
)

// followedWakeOnWire holds the fields a daemon reads, plus the envelope's dedupe key.
type followedWakeOnWire struct {
	Kind    string `json:"kind"`
	Session string `json:"session"`
	Topic   string `json:"topic"`
	Key     string `json:"-"`
}

// heardFollowedWakes reads every followed-topic publish up to the flush. The tests hand each
// message to the handler synchronously, so all its publishes precede this barrier.
func heardFollowedWakes(t *testing.T, conn *natsgo.Conn, reports *natsgo.Subscription) []followedWakeOnWire {
	t.Helper()
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush wake reports: %v", err)
	}
	count, _, err := reports.Pending()
	if err != nil {
		t.Fatalf("count wake reports: %v", err)
	}
	var heard []followedWakeOnWire
	for range count {
		msg, err := reports.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read a pending wake report: %v", err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode a wake envelope: %v", err)
		}
		var wake followedWakeOnWire
		if err := json.Unmarshal([]byte(item.Payload), &wake); err != nil {
			t.Fatalf("decode wake payload %s: %v", item.Payload, err)
		}
		if wake.Kind == followedKindOnWire {
			wake.Key = item.DedupeKey
			heard = append(heard, wake)
		}
	}
	return heard
}

func handFollowedMessage(t *testing.T, client *bus.Client, handler natsgo.MsgHandler, seq uint64) {
	t.Helper()
	stored, err := client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read stored message %d: %v", seq, err)
	}
	handler(&natsgo.Msg{Subject: stored.Subject, Data: stored.Data})
}

func registerFollowedSession(t *testing.T, rig *sessionConsumerRig, sessionID, process string, topics ...string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id": sessionID, "self_subscribed": true, "client_instance_id": process, "topics": topics,
		"delivery": map[string]any{"consumer": true, "epoch": process},
	})
	if err != nil {
		t.Fatalf("encode registration: %v", err)
	}
	rig.subscribe(t, string(body))
}

func releaseFollowedSession(t *testing.T, rig *sessionConsumerRig, sessionID string, topics ...string) {
	t.Helper()
	registerFollowedSession(t, rig, sessionID, "process-1", append([]string{contracts.LegacyAgentSubject(sessionID)}, topics...)...)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	rig.deregister(t, sessionID, fmt.Sprintf("?if_not_registered_after=%d", time.Now().Add(time.Second).UnixMilli()))
	rig.awaitNoConsumer(t, sessionID)
	rig.deps.consumers.deletes.Wait()
	testwait.Eventually(t, "the released session to be gone", func() bool {
		_, state := rig.harness.sessions.Lookup(sessionID)
		return state == session.Gone
	})
}

// reapFollowedSession runs a second listener's reaper past the grace allowance and waits for
// the serving listener to see its writes. Stopped and deleted rows both end the wait, so the
// test can reach its own assertions on a listener predating stops. The reaper's read of each
// session's entry is bounded on the rig's routes' clock (listenerDeps.clk): the real clock, or the
// clock a rig that holds its routes' bounds holds (holdRouteBounds).
func reapFollowedSession(t *testing.T, rig *sessionConsumerRig, ids ...string) {
	t.Helper()
	reapAt := time.Now().Add(store.InterestReapAllowance(store.InterestReapGrace) + time.Minute)
	reaper, err := store.Open(t.Context(), rig.harness.client.Conn, store.WithReplicas(1), store.WithClock(func() time.Time { return reapAt }), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the reaping listener's registry: %v", err)
	}
	t.Cleanup(reaper.StopWatch)
	waitForRegistry(t, reaper)
	for _, id := range ids {
		testwait.Eventually(t, "the reaping listener to hold "+id+"'s row", func() bool {
			_, cached := reaper.Cached(id)
			return cached
		})
	}
	if _, err := reaper.Reap(func(id string) (bool, error) { return sessionMayBeLive(rig.deps.clk(), rig.harness.sessions, id) }, interestLastWrite(reaper), store.InterestReapGrace); err != nil {
		t.Fatalf("reap interests: %v", err)
	}
	for _, id := range ids {
		testwait.Eventually(t, "the serving listener to see the reaper's write for "+id, func() bool {
			row, cached := rig.harness.registry.Cached(id)
			return !cached || row.MachineID == ""
		})
	}
}

// TestAReleasedSessionIsWokenByAMessageOnEachTopicItKeptAndReceivesIt checks that the durable
// reports each kept topic and that the resumed process gets both messages from its own consumer.
func TestAReleasedSessionIsWokenByAMessageOnEachTopicItKeptAndReceivesIt(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const (
		sessionID = "ses_woken_follower"
		widgets   = "notifications.github.acme.widgets.pr.3370."
		tools     = "notifications.github.acme.tools.pr.205."
	)
	releaseFollowedSession(t, rig, sessionID, widgets+">", tools+">")
	reapFollowedSession(t, rig, sessionID)
	cfg := rig.harness.config
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	conn := rig.harness.client.Conn
	reports := subscribeWakes(t, conn)
	var sequences []uint64
	for _, subject := range []string{widgets + "review", tools + "review"} {
		seq := rig.store(t, subject)
		sequences = append(sequences, seq)
		handFollowedMessage(t, rig.harness.client, handler, seq)
	}
	heard := heardFollowedWakes(t, conn, reports)
	var topics []string
	for _, wake := range heard {
		if wake.Session == sessionID {
			topics = append(topics, wake.Topic)
		}
	}
	slices.Sort(topics)
	if want := []string{tools + "review", widgets + "review"}; !slices.Equal(topics, want) || len(heard) != len(want) {
		t.Fatalf("followed-topic wakes heard = %+v, want one for %s on each kept topic %v", heard, sessionID, want)
	}
	lines := slices.Collect(strings.Lines(rig.harness.logs.Lines("legion wake report published")))
	if len(lines) != len(heard) {
		t.Fatalf("published wake log lines = %v, want %d", lines, len(heard))
	}
	for i, line := range lines {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("decode the published wake log: %v", err)
		}
		wake := heard[i]
		if fields["level"] != "INFO" || fields["kind"] != followedKindOnWire || fields["session"] != sessionID ||
			fields["topic"] != wake.Topic || fields["dedupe_key"] != wake.Key ||
			!strings.HasPrefix(wake.Key, "legion.wake.followed."+sessionID+"."+wake.Topic+".") {
			t.Errorf("published wake log = %s, want INFO for %+v", line, wake)
		}
	}

	registerFollowedSession(t, rig, sessionID, "process-2", contracts.LegacyAgentSubject(sessionID))
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID))
	if err != nil {
		t.Fatalf("pull the resumed session's consumer: %v", err)
	}
	defer pull.Stop()
	for _, seq := range sequences {
		msg, err := pull.Next(ctx)
		if err != nil || msg.StreamSeq != seq {
			t.Fatalf("resumed consumer delivered seq %d, %v; want seq %d", msg.StreamSeq, err, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
	}
}

// TestAReleasedSessionIsWokenByAFollowedTopicBeforeItsRowIsStopped covers a gone session whose
// row still belongs to this listener.
func TestAReleasedSessionIsWokenByAFollowedTopicBeforeItsRowIsStopped(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_just_released"
	releaseFollowedSession(t, rig, sessionID, followedTeamTopic)
	cfg := rig.harness.config
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	conn := rig.harness.client.Conn
	reports := subscribeWakes(t, conn)
	handFollowedMessage(t, rig.harness.client, handler, rig.store(t, followedTeamTopic))
	requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), followedTeamTopic, sessionID)
}

// TestAMessageOnATopicTheSessionNeverFollowedWakesNothing then sends a followed topic as a
// positive control for both the stopped follower and the one still owned by this listener.
func TestAMessageOnATopicTheSessionNeverFollowedWakesNothing(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const stopped, owned = "ses_stopped_follower", "ses_owned_follower"
	releaseFollowedSession(t, rig, stopped, followedTeamTopic)
	reapFollowedSession(t, rig, stopped)
	releaseFollowedSession(t, rig, owned, followedTeamTopic)
	cfg := rig.harness.config
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	conn := rig.harness.client.Conn
	reports := subscribeWakes(t, conn)
	for _, subject := range []string{"notifications.team.never-followed", followedTeamTopic} {
		handFollowedMessage(t, rig.harness.client, handler, rig.store(t, subject))
	}
	requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), followedTeamTopic, stopped, owned)
}

// TestAPrivateSubjectNeverWakesAnotherSession covers both agent subject forms, two exception
// lanes, a controller notice and the wake subject itself under an earlier build's wildcard.
func TestAPrivateSubjectNeverWakesAnotherSession(t *testing.T) {
	t.Parallel()
	oldAgent := contracts.LegacyAgentSubject("ses_somebody_else")
	assertOnlyPublicTopicWakesFollowers(t, []string{
		oldAgent,
		contracts.AgentSubject("ACME", "ses_somebody_else"),
		bus.ExceptionTopicPrefix + oldAgent,
		bus.ExceptionTopicPrefix + followedTeamTopic,
		"notifications.legion.ACME.controller",
		bus.LegionWakeTopic,
	})
}

func assertOnlyPublicTopicWakesFollowers(t *testing.T, private []string) {
	t.Helper()
	harness := newListenerDeliveryHarness(t)
	const stopped, owned = "ses_stopped_wildcard", "ses_owned_wildcard"
	putWakeFollower(t, harness, stopped, "notifications.>", true)
	putWakeFollower(t, harness, owned, "notifications.>", false)
	cfg := harness.config
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	conn := harness.client.Conn
	reports := subscribeWakes(t, conn)
	for _, subject := range append(slices.Clone(private), followedTeamTopic) {
		item := listenerTestEnvelope(subject, subject)
		item.Payload = `{}`
		ack, err := harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		handFollowedMessage(t, harness.client, handler, ack.Sequence)
	}
	requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), followedTeamTopic, stopped, owned)
}

// putWakeFollower writes the row in its wire shape so the same test can run over older listeners.
func putWakeFollower(t *testing.T, harness listenerDeliveryHarness, sessionID, topic string, stopped bool) {
	t.Helper()
	interests, err := harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	machine := harness.config.machineID
	if stopped {
		machine = ""
	}
	row := fmt.Appendf(nil, `{"session_id":%q,"machine_id":%q,"topics":[%q],"updated_at":%d,"stopped":%t}`,
		sessionID, machine, topic, time.Now().UnixMilli(), stopped)
	if _, err := interests.Put(sessionID, row); err != nil {
		t.Fatalf("store %s's interest row: %v", sessionID, err)
	}
	testwait.Eventually(t, "the listener to hold "+sessionID+"'s interest row", func() bool {
		row, cached := harness.registry.Cached(sessionID)
		return cached && row.MachineID == machine
	})
}

func requireFollowedWakes(t *testing.T, heard []followedWakeOnWire, subject string, sessions ...string) {
	t.Helper()
	var got []string
	for _, wake := range heard {
		if wake.Topic == subject {
			got = append(got, wake.Session)
		}
	}
	slices.Sort(got)
	slices.Sort(sessions)
	if len(heard) != len(sessions) || !slices.Equal(got, sessions) {
		t.Fatalf("followed-topic wakes heard = %+v, want one on %s for each of %v", heard, subject, sessions)
	}
}

// TestAMessageTheSessionPublishedItselfWakesNothing checks that a stopped follower does not wake
// itself, while another stopped follower still wakes on the message.
func TestAMessageTheSessionPublishedItselfWakesNothing(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const sender, other = "ses_sender_follower", "ses_other_follower"
	putWakeFollower(t, harness, sender, followedTeamTopic, true)
	putWakeFollower(t, harness, other, followedTeamTopic, true)
	cfg := harness.config
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	conn := harness.client.Conn
	reports := subscribeWakes(t, conn)
	item := listenerTestEnvelope(followedTeamTopic, "the-follower-sent-this")
	item.SourceSession = sender
	ack, err := harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the follower's message: %v", err)
	}
	handFollowedMessage(t, harness.client, handler, ack.Sequence)
	requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), followedTeamTopic, other)
}

// TestALowMessageOnAFollowedTopicWakesNothing holds the followed-topic wake to the rule the role
// topic's wake reads (wakesItsRole): a low message that no session sent wakes no released session,
// as a low text wakes no released pod (R5 of dispatch://INFRA-3686). The control is a med message
// on the same topic after it, which wakes the follower.
func TestALowMessageOnAFollowedTopicWakesNothing(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const follower = "ses_low_follower"
	putWakeFollower(t, harness, follower, followedTeamTopic, true)
	handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
	conn := harness.client.Conn
	reports := subscribeWakes(t, conn)
	publish := func(urgency string) {
		t.Helper()
		item := listenerTestEnvelope(followedTeamTopic, "followed-"+urgency)
		item.Urgency = urgency
		ack, err := harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store the %s message: %v", urgency, err)
		}
		handFollowedMessage(t, harness.client, handler, ack.Sequence)
	}
	publish("low")
	requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), followedTeamTopic)
	publish("med")
	requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), followedTeamTopic, follower)
}
