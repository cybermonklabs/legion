package main

import (
	"encoding/json"
	"fmt"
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
		forged = append(forged, forger.directGet(t, subject, false), forger.directGet(t, subject, true))
	}

	guid := id.New()
	githubEvent := contracts.Envelope{
		EventID:        id.New(),
		Source:         "github",
		SourceEventID:  guid,
		Topic:          github,
		DedupeKey:      "github." + guid,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "octo-org/octo-repo#1 opened",
		Payload:        `{"kind":"pr","action":"opened","repo":"octo-org/octo-repo"}`,
		TraceID:        id.New(),
	}
	if err := rig.harness.client.PublishEachWithin(testwait.Context(t), githubEvent, nil); err != nil {
		t.Fatalf("publish the GitHub event as the webhook listener does: %v", err)
	}
	dispatchEvent := contracts.Envelope{
		EventID:        "dispatch-7001",
		Source:         "dispatch",
		SourceEventID:  "7001",
		Topic:          dispatch,
		DedupeKey:      "dispatch-7001",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "OCTO-1 comment.created",
		Payload:        `{"type":"comment.created"}`,
		TraceID:        "dispatch-7001",
	}
	if err := testwait.Receive(t, "the outbox publish of the Dispatch event", rig.harness.client.WindowUntil(nil).PublishAsync(dispatchEvent)); err != nil {
		t.Fatalf("publish the Dispatch event as Dispatch's outbox does: %v", err)
	}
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

// directGet writes a forged envelope on subject into the forger's stream under the Nats-Msg-Id
// the lane's publisher would put on it, sends a direct get of it with subject as the reply, and
// returns the copy once the notification stream holds it on subject: with the direct get's
// headers, or with none at all for noHdr ({"no_hdr":true}).
func (f *laneForger) directGet(t *testing.T, subject string, noHdr bool) laneForgery {
	t.Helper()
	f.next++
	key := "lane.forge." + strconv.Itoa(f.next)
	item := listenerTestEnvelope(subject, "forged-"+id.New())
	item.Source = "dispatch"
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
