package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/laneaccept"
)

// laneForgeStream is a stream of the test's own that allows direct gets, as a KV bucket does: a
// user that may write a subject of it and send a direct get of that subject has the server publish
// the stored bytes on any reply subject the user names.
const laneForgeStream = "LANE_FORGE"

// laneForgery is a copy a direct get's answer stored on a lane subject: the sequence the
// notification stream stored it at, and the reason the lane's rule refuses it for.
type laneForgery struct {
	subject string
	seq     uint64
	reason  laneaccept.Reason
	item    contracts.Envelope
}

// A session that follows a topic on GitHub's lane and one on Dispatch's lane is relayed only the
// messages the lane's own publisher stored there. A direct get's answer whose reply subject is the
// lane subject is stored with the direct get's headers, and with no_hdr with no header at all; the
// relay acknowledges each undelivered, counts it under the reader session_delivery and the reason,
// and logs it once at WARN. The webhook listener's publish of a GitHub event and Dispatch's outbox
// publish of an issue event, both through the bus client as those publishers make them, reach the
// session. A role forward stored on the session's agent subject, away from its envelope's topic, is
// the control that the rule judges only the lanes it covers: it reaches the session too.
func TestSessionDeliveryTakesOnlyGenuinePublishes(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID, role = "ses_lane_reader", "lane-reader-holder"
	github := contracts.GithubRepositoryPrefix("octo-org", "octo-repo") + ".pr.1.opened"
	dispatch := contracts.LegacyDispatchIssueSubject("OCTO-1", "comment.created")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", github, dispatch))
	rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
	// The relay is running and has delivered everything stored so far once the marker arrives,
	// so the frames below are read from a settled run.
	rig.noneThroughMarker(t, standIn, sessionID)

	forger := newLaneForger(t, rig)
	var forged []laneForgery
	for _, subject := range []string{github, dispatch} {
		forged = append(forged, forger.directGet(t, subject, false, ""), forger.directGet(t, subject, true, ""))
	}

	githubEvent, _ := publishGitHubEvent(t, rig.harness.client, github)
	dispatchEvent, _ := publishDispatchEvent(t, rig.harness.client, dispatch, 7001)
	// The role message goes to the holder's agent subject as the role lane forwards it
	// (roleForward), through the stored forward the lane and the publish route both make.
	agent := contracts.LegacyAgentSubject(sessionID)
	roleMessage := roleForward{item: newEnvelope("agent", contracts.RoleTopicPrefix+role, "for the role's holder"), sessionID: sessionID}
	forward := roleMessage.forwarded()
	if _, err := rig.harness.config.forwardAndWait(agent, forward, roleMessage.msgID(agent), roleForwardBound(), bus.Keep{}); err != nil {
		t.Fatalf("forward the message of role %s to its holder's agent subject %s: %v", role, agent, err)
	}

	// The relay sends in stream order, so the GitHub event arriving first is the proof that no
	// copy stored before it was sent.
	frames := standIn.receive(t, 3)
	for _, frame := range frames {
		for _, forgery := range forged {
			if frame.seq == forgery.seq {
				t.Fatalf("the session was sent the direct get's answer stored on %s at sequence %d (event %s), which the lane's rule refuses as %s; frames %v",
					forgery.subject, forgery.seq, forgery.item.EventID, forgery.reason, frameEvents(frames))
			}
		}
	}
	requireFrames(t, frames, githubEvent, dispatchEvent, forward)
	if stored := frames[2].msg.Header.Get(relayHeaderSubject); stored == forward.Topic || laneaccept.Covers(stored) {
		t.Fatalf("the role forward was stored on %s with its envelope's topic %s; the control needs a copy away from its topic on a lane the rule does not cover", stored, forward.Topic)
	}
	// Every forged copy is below the last frame, so a consumer acknowledged through it holds none
	// of them for a later delivery.
	awaitAcked(t, rig.consumers, sessionID, frames[2].seq)
	rig.noneThroughMarker(t, standIn, sessionID)

	body := registryBody(t, rig.harness.metrics)
	for _, reason := range []laneaccept.Reason{laneaccept.DirectGetHeader, laneaccept.MsgIDMismatch} {
		series := `envoy_notification_dropped_total{reader="session_delivery",reason="` + string(reason) + `"}`
		if got := counterValue(t, body, series); got != 2 {
			t.Errorf("%s = %d, want 2 (one GitHub-lane and one Dispatch-lane copy)", series, got)
		}
	}
	const refusedLine = "session relay refused a copy on a lane one publisher owns and acknowledged it undelivered"
	for _, forgery := range forged {
		lines := linesIn(rig.harness.logs.String(), refusedLine, map[string]any{
			"level":      "WARN",
			"session_id": sessionID,
			"subject":    forgery.subject,
			"stream_seq": float64(forgery.seq),
			"reason":     string(forgery.reason),
		})
		if len(lines) != 1 {
			t.Errorf("the relay logged %d WARN lines %q for the copy on %s at sequence %d (%s), want 1", len(lines), refusedLine, forgery.subject, forgery.seq, forgery.reason)
		}
	}
}

// laneUnreadableMode is a payload whose delivery mode no session can be shown to advertise: the
// fan-out refuses it for a session on consumer delivery with a delivery_failed exception
// (TestTheFanoutReportsARefusalOfASessionOnConsumerDelivery).
const laneUnreadableMode = `{"delivery":{"mode":"bogus"}}`

// The durable's fan-out acts on a message of Dispatch's lane or GitHub's lane only as the lane's
// own publisher stored it. A session that follows a topic of each lane was released, so a message
// on either topic owes it a followed-topic wake, and a live session on consumer delivery follows
// them too, so a message whose delivery mode cannot be read owes an exception. A direct get's
// answer whose reply subject is the lane subject, stored with the direct get's headers or with
// no_hdr with none, carries such a mode: the fan-out acknowledges each with no wake and no
// exception, counts it under the reader listener_fanout and the reason, and logs it once at WARN.
// The webhook listener's publish of a GitHub event and Dispatch's outbox publish of an issue event
// still wake the released session.
func TestListenerFanoutTakesOnlyGenuinePublishes(t *testing.T) {
	t.Parallel()
	// Unowned, so no relay runs: the durable bound below is the one path that reads the lanes.
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	const released, live = "ses_lane_released", "ses_lane_live"
	github := contracts.GithubRepositoryPrefix("octo-org", "octo-repo") + ".pr.2.opened"
	dispatch := contracts.LegacyDispatchIssueSubject("OCTO-2", "comment.created")
	releaseFollowedSession(t, rig.sessionConsumerRig, released, github, dispatch)
	rig.subscribe(t, consumerRegistration(live, "epoch-1", github, dispatch))
	durable := "listener-lane-" + id.New()
	bindLaneDurable(t, rig, durable, github, dispatch)
	conn := rig.harness.client.Conn
	wakes := subscribeWakes(t, conn)
	exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+">")

	forger := newLaneForger(t, rig)
	var forged []laneForgery
	for _, subject := range []string{github, dispatch} {
		for _, noHdr := range []bool{false, true} {
			forgery := forger.directGet(t, subject, noHdr, laneUnreadableMode)
			awaitFanoutFinished(t, rig, durable, forgery.seq)
			forged = append(forged, forgery)
		}
	}
	if heard := heardFollowedWakes(t, conn, wakes); len(heard) != 0 {
		t.Errorf("the direct get's answers raised followed-topic wakes %+v, want none", heard)
	}
	for _, subject := range []string{github, dispatch} {
		if raised := exceptionFramesThroughMarker(t, rig.harness.client, exceptions, subject); len(raised) != 0 {
			t.Errorf("the direct get's answers on %s raised %d delivery exceptions, want none: %+v", subject, len(raised), raised)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	_, githubSeq := publishGitHubEvent(t, rig.harness.client, github)
	awaitFanoutFinished(t, rig, durable, githubSeq)
	_, dispatchSeq := publishDispatchEvent(t, rig.harness.client, dispatch, 7002)
	awaitFanoutFinished(t, rig, durable, dispatchSeq)
	var woken []string
	heard := heardFollowedWakes(t, conn, wakes)
	for _, wake := range heard {
		if wake.Session == released {
			woken = append(woken, wake.Topic)
		}
	}
	slices.Sort(woken)
	if want := []string{dispatch, github}; !slices.Equal(woken, want) || len(heard) != len(want) {
		t.Fatalf("the genuine publishes raised followed-topic wakes %+v, want one for %s on each of %v", heard, released, want)
	}

	body := registryBody(t, rig.harness.metrics)
	for _, reason := range []laneaccept.Reason{laneaccept.DirectGetHeader, laneaccept.MsgIDMismatch} {
		series := `envoy_notification_dropped_total{reader="listener_fanout",reason="` + string(reason) + `"}`
		if got := counterValue(t, body, series); got != 2 {
			t.Errorf("%s = %d, want 2 (one GitHub-lane and one Dispatch-lane copy)", series, got)
		}
	}
	const refusedLine = "listener durable refused a copy on a lane one publisher owns and acknowledged it with no wake and no exception"
	for _, forgery := range forged {
		lines := linesIn(rig.harness.logs.String(), refusedLine, map[string]any{
			"level":      "WARN",
			"subject":    forgery.subject,
			"stream_seq": float64(forgery.seq),
			"reason":     string(forgery.reason),
		})
		if len(lines) != 1 {
			t.Errorf("the durable logged %d WARN lines %q for the copy on %s at sequence %d (%s), want 1", len(lines), refusedLine, forgery.subject, forgery.seq, forgery.reason)
		}
	}
}

// bindLaneDurable binds a durable of the test's own, filtered on subjects, to the listener's
// durable handler as bindTestDurable does, on a connection of its own: the rig's client holds one
// subscription, and this durable reads more than one lane. The handler's deliveries carry their
// acknowledgement subjects, so it acknowledges and reads metadata as on the listener's own durable.
func bindLaneDurable(t *testing.T, rig *relayRig, name string, subjects ...string) {
	t.Helper()
	conn := testnats.Connect(t, rig.url)
	inbox := natsgo.NewInbox()
	subscription, err := conn.Subscribe(inbox, jetStreamDeliveryHandler(rig.harness.config))
	if err != nil {
		t.Fatalf("subscribe the durable's deliver subject: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the durable's subscription: %v", err)
	}
	config := natsgo.ConsumerConfig{
		Durable:        name,
		DeliverSubject: inbox,
		FilterSubjects: subjects,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        consumerAckWait,
		MaxAckPending:  consumerMaxAckPending,
		MaxDeliver:     consumerMaxDeliver,
	}
	if _, err := rig.harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the test's durable on %v: %v", subjects, err)
	}
}

// publishGitHubEvent publishes a GitHub event on topic as the webhook listener's route does
// (bus.Client.PublishEachWithin), and returns it with the sequence the stream stored it at.
func publishGitHubEvent(t *testing.T, client *bus.Client, topic string) (contracts.Envelope, uint64) {
	t.Helper()
	guid := id.New()
	item := contracts.Envelope{
		EventID:        id.New(),
		Source:         "github",
		SourceEventID:  guid,
		Topic:          topic,
		DedupeKey:      "github." + guid,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "octo-org/octo-repo pull request opened",
		Payload:        `{"kind":"pr","action":"opened","repo":"octo-org/octo-repo"}`,
		TraceID:        id.New(),
	}
	if err := client.PublishEachWithin(testwait.Context(t), item, nil); err != nil {
		t.Fatalf("publish the GitHub event as the webhook listener does: %v", err)
	}
	stored, err := client.JS().GetLastMsg(bus.Stream, topic)
	if err != nil {
		t.Fatalf("read back the GitHub event on %s: %v", topic, err)
	}
	return item, stored.Sequence
}

// publishDispatchEvent publishes Dispatch's event number n on topic as Dispatch's outbox does
// (bus.Client.WindowUntil, Sender.PublishAsync), with the envelope its outbox builds, and returns
// it with the sequence the stream stored it at.
func publishDispatchEvent(t *testing.T, client *bus.Client, topic string, n int) (contracts.Envelope, uint64) {
	t.Helper()
	eventID := "dispatch-" + strconv.Itoa(n)
	item := contracts.Envelope{
		EventID:        eventID,
		Source:         "dispatch",
		SourceEventID:  strconv.Itoa(n),
		Topic:          topic,
		DedupeKey:      eventID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "comment.created",
		Payload:        `{"type":"comment.created"}`,
		TraceID:        eventID,
	}
	if err := testwait.Receive(t, "the outbox publish of the Dispatch event", client.WindowUntil(nil).PublishAsync(item)); err != nil {
		t.Fatalf("publish the Dispatch event as Dispatch's outbox does: %v", err)
	}
	stored, err := client.JS().GetLastMsg(bus.Stream, topic)
	if err != nil {
		t.Fatalf("read back the Dispatch event on %s: %v", topic, err)
	}
	return item, stored.Sequence
}

// laneForger stores forged envelopes on lane subjects of rig's notification stream as a direct
// get's answers, from a connection of its own.
type laneForger struct {
	rig  *relayRig
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
	next int
}

func newLaneForger(t *testing.T, rig *relayRig) *laneForger {
	t.Helper()
	conn := testnats.Connect(t, rig.url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the forger's JetStream context: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: laneForgeStream, Subjects: []string{"lane.forge.>"}, AllowDirect: true, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("create the forger's stream: %v", err)
	}
	return &laneForger{rig: rig, conn: conn, js: js}
}

// directGet writes a forged envelope on subject, carrying payload when it is not empty, into the
// forger's stream under the Nats-Msg-Id the lane's publisher would put on it, sends a direct get of
// it with subject as the reply, and returns the copy once the notification stream holds it on
// subject: with the direct get's headers, or with none at all for noHdr ({"no_hdr":true}).
func (f *laneForger) directGet(t *testing.T, subject string, noHdr bool, payload string) laneForgery {
	t.Helper()
	f.next++
	key := "lane.forge." + strconv.Itoa(f.next)
	item := listenerTestEnvelope(subject, "forged-"+id.New())
	item.Source = "dispatch"
	if payload != "" {
		item.Payload = payload
	}
	msgID := laneaccept.MsgID(item)
	write := natsgo.NewMsg(key)
	write.Header.Set(natsgo.MsgIdHdr, msgID)
	write.Data = marshalListenerEnvelope(t, item)
	if _, err := f.js.PublishMsg(write); err != nil {
		t.Fatalf("write the forged envelope on %s: %v", key, err)
	}
	var request []byte
	reason := laneaccept.DirectGetHeader
	if noHdr {
		request, reason = []byte(`{"no_hdr":true}`), laneaccept.MsgIDMismatch
	}
	if err := f.conn.PublishRequest("$JS.API.DIRECT.GET."+laneForgeStream+"."+key, subject, request); err != nil {
		t.Fatalf("send the direct get of %s with reply %s: %v", key, subject, err)
	}
	if err := f.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the direct get of %s: %v", key, err)
	}
	stored := testwait.Until(t, fmt.Sprintf("the notification stream to store the direct get's answer of %s on %s", key, subject), func() (*natsgo.RawStreamMsg, bool) {
		last, err := f.rig.harness.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			return nil, false
		}
		var answer contracts.Envelope
		return last, json.Unmarshal(last.Data, &answer) == nil && answer.EventID == item.EventID
	})
	switch {
	case noHdr && len(stored.Header) != 0:
		t.Fatalf("the no_hdr answer stored on %s at sequence %d carries headers %v, want none", subject, stored.Sequence, stored.Header)
	case !noHdr && (stored.Header.Get("Nats-Stream") != laneForgeStream || stored.Header.Get(natsgo.MsgIdHdr) != msgID):
		t.Fatalf("the answer stored on %s at sequence %d carries headers %v, want the direct get's and Nats-Msg-Id %s", subject, stored.Sequence, stored.Header, msgID)
	}
	return laneForgery{subject: subject, seq: stored.Sequence, reason: reason, item: item}
}
