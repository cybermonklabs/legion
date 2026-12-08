//go:build natslive

package main

// edge_frame_rule_test.go holds the shared listener's per-frame rule for a session bound to an
// agent token (edgeBoundVerdict, agentFrameVerdict) to what an outside session receives through
// the edge's relay socket: a frame reaches the socket only for a project its token sees, as the
// session's own message, whatever a stored record, a role claim or the session's consumer says.
// Each attack row first shows the channel it uses is live (a frame of the token's own project
// sent the same way arrives), then that the other project's frame does not, and that the relay
// logged it withheld. The rows run on the relay socket's rig (relay_socket_fixture_test.go): the
// shared listener's relay, and the edge's socket in front of it.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// scopeProject is the project the scope rig's tokens see (relaySocketProject), and
// scopeOtherProject the project no token of the rig sees.
const (
	scopeProject      = relaySocketProject
	scopeOtherProject = "PUB"
)

// scopeRig is the relay socket's rig with the shared listener's publish route wired as main
// wires it, so a role message reaches its holder.
type scopeRig struct {
	*relaySocketRig
}

func newScopeRig(t *testing.T) *scopeRig {
	t.Helper()
	rig := newRelaySocketRig(t)
	withPublishRoute(t, rig.owner.deps)
	return &scopeRig{relaySocketRig: rig}
}

// scopeFrame is one msg frame a socket received: the stored subject its relay header names and
// the envelope it carries.
type scopeFrame struct {
	subject string
	item    contracts.Envelope
	raw     string
}

// takeScopeFrames reads the socket's next n msg frames within the bound, answering each received
// and done as a session that wrote it does, and fails the test on any other frame or a close.
func takeScopeFrames(t *testing.T, client *relaySocketClient, n int, within time.Duration) []scopeFrame {
	t.Helper()
	deadline := time.After(within)
	var frames []scopeFrame
	for len(frames) < n {
		select {
		case frame := <-client.frames:
			if frame.Op != "msg" {
				t.Fatalf("the socket sent %s, want a msg frame", frame.raw)
			}
			read := scopeFrame{raw: frame.raw}
			if subjects := frame.Headers[relayHeaderSubject]; len(subjects) > 0 {
				read.subject = subjects[0]
			}
			_ = json.Unmarshal(frame.data(t), &read.item)
			client.pub(frame.Reply, relayReplyReceived)
			client.pub(frame.Reply, relayReplyDone)
			frames = append(frames, read)
		case err := <-client.closed:
			t.Fatalf("the socket closed (%v) after %d of %d frames", err, len(frames), n)
		case <-deadline:
			t.Fatalf("the socket sent %d of %d frames within %s: %v", len(frames), n, within, scopeFrameTopics(frames))
		}
	}
	return frames
}

// noScopeFrame fails the test when the socket sends a msg frame within the window.
func noScopeFrame(t *testing.T, client *relaySocketClient, window time.Duration, what string) {
	t.Helper()
	select {
	case frame := <-client.frames:
		t.Fatalf("%s: the socket sent %s within %s, want nothing", what, frame.raw, window)
	case <-time.After(window):
	}
}

func scopeFrameTopics(frames []scopeFrame) []string {
	topics := make([]string, len(frames))
	for i, frame := range frames {
		topics[i] = frame.item.Topic + " (" + frame.item.EventID + ")"
	}
	return topics
}

// storeScopeEvent stores a new envelope on subject and returns it.
func storeScopeEvent(t *testing.T, rig *scopeRig, subject string) contracts.Envelope {
	t.Helper()
	item := listenerTestEnvelope(subject, "edge-scope-"+id.New())
	if _, err := rig.owner.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return item
}

// registerScopeSession opens session's relay socket at the edge with a token of scopeProject and
// registers the session through the edge, following topics: the socket first, so every frame its
// relay sends finds it.
func registerScopeSession(t *testing.T, rig *scopeRig, session string, topics ...string) (*relaySocketClient, edgeAgentCredential) {
	t.Helper()
	credential := rig.credential(t, relaySocketPerson)
	client := rig.openWith(t, session, credential)
	client.subscribeOwn(session)
	rig.register(t, credential, session, "epoch-1", topics...)
	return client, credential
}

// watchRelay subscribes the relay subject of session bound to credential's token directly, so a
// row sees what the relay itself published.
func watchRelay(t *testing.T, rig *scopeRig, credential edgeAgentCredential, session string) *natsgo.Subscription {
	t.Helper()
	conn := testnats.Connect(t, rig.owner.url)
	subject := relayFrameSubject(t, credential, session)
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("watch %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch of %s: %v", subject, err)
	}
	return sub
}

// relayTopics is the envelope topic of every relay frame the watch received so far, in order: a
// connection probe is no frame, and a message whose body is no envelope is named by its body.
func relayTopics(t *testing.T, sub *natsgo.Subscription) []string {
	t.Helper()
	var topics []string
	for {
		msg, err := sub.NextMsg(200 * time.Millisecond)
		if err != nil {
			return topics
		}
		if _, probe := msg.Header[bus.ConnectionProbeHeader]; probe {
			continue
		}
		topic, named, _ := exactFrameTopic(msg.Data)
		if !named {
			topic = string(msg.Data)
		}
		topics = append(topics, topic)
	}
}

// requireWithheld fails the test unless the shared listener's relay logged want frames of session
// withheld (acknowledgeWithheld).
func requireWithheld(t *testing.T, rig *scopeRig, session string, want int) {
	t.Helper()
	var withheld []string
	for _, line := range edgeLogLines(rig.owner.harness.logs.String(), "INFO", "listener withheld a frame") {
		if line["session_id"] == session {
			withheld = append(withheld, fmt.Sprintf("%v (%v)", line["subject"], line["reason"]))
		}
	}
	if len(withheld) != want {
		t.Fatalf("the relay logged %d frames of %s withheld, %v, want %d", len(withheld), session, withheld, want)
	}
}

// The shared listener relays a session the edge registered only the frames of the projects its
// token sees. Its own traffic arrives: a send in each agent-subject form the edge accepts, a role
// message of its project forwarded to it as the holder, and an event of its project. Paths that
// put another project's frame in front of the session are each closed at the frame: a message on
// its own agent subject of another project, a role claim naming the session as the holder of
// another project's role, granted at its registration or after it, another project's subject
// added to the session's own consumer, and a role-marked send of another project's role.
func TestAnEdgeRelaysOnlyItsTokensProjects(t *testing.T) {
	// Not parallel: it holds quiet windows: no further frame reaches the socket within 1 s
	// (noScopeFrame), and the relay's own publishes are read until 200 ms pass with none
	// (relayTopics).
	const ownIssue = "notifications.dispatch.issue." + scopeProject + ".PRIV-1.comment.created"
	const otherIssue = "notifications.dispatch.issue." + scopeOtherProject + ".PUB-1.comment.created"

	t.Run("its own traffic arrives", func(t *testing.T) {
		rig := newScopeRig(t)
		const session, peer = "ses_scope_own", "ses_scope_peer"
		newForm := contracts.AgentSubject(scopeProject, session)
		client, credential := registerScopeSession(t, rig, session, newForm, "notifications.dispatch.issue."+scopeProject+".>")
		peerCredential := rig.credential(t, relaySocketPerson)
		rig.register(t, peerCredential, peer, "epoch-1")
		const role = "legion-priv-priv-1-tester"
		requireStatus(t, rig.call(t, credential, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, session, role)),
			http.StatusOK, "the claim of "+role)

		sent := rig.call(t, peerCredential, http.MethodPost, "/v1/messages/send",
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"from a peer of the project","source":"agent"}`, session, peer))
		requireStatus(t, sent, http.StatusOK, "the peer's send")
		var send listenerwire.SendResponse
		if err := json.Unmarshal(sent.Body.Bytes(), &send); err != nil {
			t.Fatalf("decode the send's answer %s: %v", sent.Body.String(), err)
		}
		roleSubject := contracts.RoleSubject(scopeProject, role)
		published := rig.call(t, peerCredential, http.MethodPost, "/v1/messages/publish",
			fmt.Sprintf(`{"topic":%q,"message":"for the role's holder","source":"agent","source_session":%q}`, roleSubject, peer))
		if published.Code != http.StatusOK && published.Code != http.StatusAccepted {
			t.Fatalf("the publish to %s: status %d (%s), want it taken", roleSubject, published.Code, published.Body.String())
		}
		direct := storeScopeEvent(t, rig, newForm)
		issue := storeScopeEvent(t, rig, ownIssue)

		frames := takeScopeFrames(t, client, 4, 15*time.Second)
		var events, topics []string
		for _, frame := range frames {
			events = append(events, frame.item.EventID)
			topics = append(topics, frame.item.Topic)
		}
		for _, want := range []contracts.Envelope{send.Envelope, direct, issue} {
			if !slices.Contains(events, want.EventID) {
				t.Errorf("the message on %s (%s) never reached the socket; it received %v", want.Topic, want.EventID, scopeFrameTopics(frames))
			}
		}
		if !slices.Contains(topics, roleSubject) {
			t.Errorf("the role message on %s never reached its holder's socket; it received %v", roleSubject, scopeFrameTopics(frames))
		}
		noScopeFrame(t, client, time.Second, "after its own four messages")
		requireWithheld(t, rig, session, 0)
	})

	t.Run("a message on its own agent subject of no project its token sees", func(t *testing.T) {
		rig := newScopeRig(t)
		const session = "ses_scope_forwards"
		client, credential := registerScopeSession(t, rig, session)
		own := contracts.LegacyAgentSubject(session)
		relay := watchRelay(t, rig, credential, session)
		store := func(data []byte) {
			t.Helper()
			if _, err := rig.owner.harness.client.JS().Publish(own, data); err != nil {
				t.Fatalf("store a message on %s: %v", own, err)
			}
		}
		// Each is stored on the session's own agent subject, where a forward lands, so only the
		// topic its envelope names, or an envelope that does not decode, can withhold it.
		for _, topic := range []string{
			"notifications.github.acme.pub.pr.7",                   // a forward of a GitHub event
			contracts.LegacyAgentSubject("ses_scope_someone_else"), // a forward of another session's message
			contracts.AgentSubject(scopeOtherProject, session),     // its own agent subject under a project it does not see
			"notifications.team.priv",                              // a forward of a topic of no project
		} {
			store(marshalListenerEnvelope(t, listenerTestEnvelope(topic, "edge-scope-forward-"+id.New())))
		}
		store([]byte("not an envelope"))
		direct := storeScopeEvent(t, rig, own)
		frames := takeScopeFrames(t, client, 1, 10*time.Second)
		if frames[0].item.EventID != direct.EventID {
			t.Fatalf("the socket's first frame is %s, want the message %s to the session: a frame stored before it reached the socket", frames[0].raw, direct.EventID)
		}
		noScopeFrame(t, client, time.Second, "after the message to the session")
		requireWithheld(t, rig, session, 5)
		// The relay withheld them itself: it published the message to the session alone.
		if published := relayTopics(t, relay); !slices.Equal(published, []string{own}) {
			t.Fatalf("the relay published frames of %v on the relay subject, want only the message to the session on %s", published, own)
		}
	})

	t.Run("a role claim naming it for another project's role", func(t *testing.T) {
		rig := newScopeRig(t)
		const session = "ses_scope_claimed"
		client, credential := registerScopeSession(t, rig, session)
		relay := watchRelay(t, rig, credential, session)
		const own, other = "legion-priv-priv-2-tester", "legion-pub-pub-2-tester"
		requireStatus(t, rig.call(t, credential, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, session, own)),
			http.StatusOK, "the claim of "+own)
		// The claim of the other project's role is written to the role bucket as a forged
		// record would be: the shared listener refuses the claim itself under the hold.
		if _, err := rig.owner.deps.registry.SetRole(session, "test-machine", other, false); err != nil {
			t.Fatalf("write the claim of %s naming %s: %v", other, session, err)
		}
		publishInHouseRole(t, rig, other)
		publishInHouseRole(t, rig, own)
		// The forwards are stored in the order they were made, and the relay sends in stream
		// order, so the first frame being the second forward shows the first was withheld.
		frames := takeScopeFrames(t, client, 1, 10*time.Second)
		if want := contracts.RoleSubject(scopeProject, own); frames[0].item.Topic != want {
			t.Fatalf("the socket's first frame carries %s, want the role message of %s: the role message of %s reached its socket",
				frames[0].item.Topic, want, contracts.RoleSubject(scopeOtherProject, other))
		}
		noScopeFrame(t, client, time.Second, "after the role message of "+scopeProject)
		requireWithheld(t, rig, session, 1)
		if published := relayTopics(t, relay); !slices.Equal(published, []string{contracts.RoleSubject(scopeProject, own)}) {
			t.Fatalf("the relay published frames of %v on the relay subject, want only the role message of %s", published, contracts.RoleSubject(scopeProject, own))
		}
	})

	// requireOnlyOwnIssue fails the test unless the socket's first frame, and the relay's only
	// publish, is own, stored after the other project's forward: the forward was withheld.
	requireOnlyOwnIssue := func(t *testing.T, rig *scopeRig, session string, client *relaySocketClient, relay *natsgo.Subscription, own contracts.Envelope, other string) {
		t.Helper()
		frames := takeScopeFrames(t, client, 1, 15*time.Second)
		if frames[0].item.EventID != own.EventID {
			t.Fatalf("the socket's first frame is %s on %s (topic %s), want %s's event %s: the role message of %s reached its socket",
				frames[0].item.EventID, frames[0].subject, frames[0].item.Topic, scopeProject, own.EventID, other)
		}
		noScopeFrame(t, client, time.Second, "after the event of "+scopeProject)
		requireWithheld(t, rig, session, 1)
		if published := relayTopics(t, relay); !slices.Equal(published, []string{ownIssue}) {
			t.Fatalf("the relay published frames of %v on the relay subject, want only %s's event", published, scopeProject)
		}
	}

	t.Run("D a role of another project another writer grants it after its registration", func(t *testing.T) {
		rig := newScopeRig(t)
		const session, infraRole = "ses_scope_late_claim", "legion-infra-infra-8-reviewer"
		client, credential := registerScopeSession(t, rig, session, "notifications.dispatch.issue."+scopeProject+".>")
		relay := watchRelay(t, rig, credential, session)
		if _, err := rig.owner.deps.registry.SetRole(session, "shared-listener", infraRole, false); err != nil {
			t.Fatalf("write the claim of %s naming %s: %v", infraRole, session, err)
		}
		testwait.Eventually(t, "the role claim copy to name the claim", func() bool {
			held, err := rig.owner.deps.registry.RolesHeldBy(session)
			return err == nil && slices.Contains(held, infraRole)
		})
		publishInHouseRole(t, rig, infraRole)
		own := storeScopeEvent(t, rig, ownIssue)
		requireOnlyOwnIssue(t, rig, session, client, relay, own, contracts.RoleSubject("INFRA", infraRole))
	})

	t.Run("another project's subject added to its consumer", func(t *testing.T) {
		rig := newScopeRig(t)
		const session = "ses_scope_refiltered"
		client, credential := registerScopeSession(t, rig, session, "notifications.dispatch.issue."+scopeProject+".>")
		// The relay restarts the session's consumer on its stored filter when its run starts, so
		// the update below waits for a frame of that run: the restart has happened, and the
		// update is the consumer's filter from then on.
		first := storeScopeEvent(t, rig, ownIssue)
		if frames := takeScopeFrames(t, client, 1, 10*time.Second); frames[0].item.EventID != first.EventID {
			t.Fatalf("the socket's first frame is %s, want the event %s", frames[0].raw, first.EventID)
		}
		relay := watchRelay(t, rig, credential, session)
		name, ok := bus.SessionConsumerName(session)
		if !ok {
			t.Fatalf("no consumer name for %s", session)
		}
		js := rig.owner.harness.client.JS()
		info, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			t.Fatalf("read %s's consumer %s: %v", session, name, err)
		}
		config := info.Config
		if config.FilterSubject != "" {
			config.FilterSubjects = []string{config.FilterSubject}
			config.FilterSubject = ""
		}
		config.FilterSubjects = append(config.FilterSubjects, "notifications.dispatch.issue."+scopeOtherProject+".>")
		// The update a listener-grant user can send (CONSUMER.CREATE carries updates), with no
		// record of the session's changed at all.
		if _, err := js.UpdateConsumer(bus.Stream, &config); err != nil {
			t.Fatalf("add %s's issues to %s's consumer: %v", scopeOtherProject, session, err)
		}
		other := storeScopeEvent(t, rig, otherIssue)
		own := storeScopeEvent(t, rig, ownIssue)
		frames := takeScopeFrames(t, client, 1, 10*time.Second)
		if frames[0].item.EventID != own.EventID {
			t.Fatalf("the socket's first frame is %s on %s, want %s's event %s: the event of %s (%s) the consumer was given reached it",
				frames[0].item.EventID, frames[0].subject, scopeProject, own.EventID, scopeOtherProject, other.EventID)
		}
		noScopeFrame(t, client, time.Second, "after the event of "+scopeProject)
		requireWithheld(t, rig, session, 1)
		if published := relayTopics(t, relay); !slices.Equal(published, []string{ownIssue}) {
			t.Fatalf("the relay published frames of %v on the relay subject, want only %s's event", published, scopeProject)
		}
	})

	t.Run("a role-marked send forwarded to it, of another project and of its own", func(t *testing.T) {
		// A role-marked send (item.Role set) is a role's message forwarded to the claim's holder
		// on the holder's own agent subject, which Dispatch's API sends and the kept lane and a
		// takeover hand over. Its topic is an agent subject, not the role lane, so the rule reads
		// its role mark: a forged claim can name an outside session for another project's role and
		// have the send reach it on its own subject (F1), and a copy kept or taken for the
		// session's own project's role keeps the previous holder's subject (F2). Both are judged
		// by the role, not by the subject they are stored on.
		rig := newScopeRig(t)
		const session = "ses_scope_role_marked"
		client, _ := registerScopeSession(t, rig, session)
		own := contracts.LegacyAgentSubject(session)
		const otherRole, ownRole = "legion-pub-pub-3-tester", "legion-priv-priv-3-tester"
		// Both claims are written to the role bucket as a forged record would be: the shared
		// listener refuses the claim of the other project's role itself under the hold.
		for _, role := range []string{otherRole, ownRole} {
			if _, err := rig.owner.deps.registry.SetRole(session, "test-machine", role, false); err != nil {
				t.Fatalf("write the claim of %s naming %s: %v", role, session, err)
			}
		}
		store := func(item contracts.Envelope) contracts.Envelope {
			t.Helper()
			if _, err := rig.owner.harness.client.JS().Publish(own, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("store a frame on %s: %v", own, err)
			}
			return item
		}
		// 1 CONTROL other project's role as a role-lane forward (topic = the role lane): withheld.
		otherForward := store(listenerTestEnvelope(contracts.RoleTopicPrefix+otherRole, "scope-other-forward-"+id.New()))
		// 2 F1 other project's role as a role-marked send (topic = the session's own subject): withheld.
		f1 := listenerTestEnvelope(own, "scope-f1-"+id.New())
		f1.Role = otherRole
		f1 = store(f1)
		// 3 F2 its own project's role as a kept role-marked send (topic = the previous holder's subject): delivered.
		f2 := listenerTestEnvelope(contracts.LegacyAgentSubject("ses_scope_previous_holder"), "scope-f2-"+id.New())
		f2.Role = ownRole
		f2 = store(f2)
		// 4 CONTROL its own project's role as a role-lane forward (topic = the role lane): delivered.
		ownForward := store(listenerTestEnvelope(contracts.RoleTopicPrefix+ownRole, "scope-own-forward-"+id.New()))

		got := map[string]bool{}
		deadline := time.Now().Add(listenerWaitBound(t))
		for !got[ownForward.EventID] && time.Now().Before(deadline) {
			for _, frame := range takeScopeFrames(t, client, 1, time.Until(deadline)) {
				got[frame.item.EventID] = true
			}
		}
		noScopeFrame(t, client, time.Second, "after its own project's role messages")
		if got[otherForward.EventID] {
			t.Errorf("the other project's role-lane forward (%s) reached the socket", otherForward.EventID)
		}
		if got[f1.EventID] {
			t.Errorf("F1: the other project's role-marked send (%s) reached the socket", f1.EventID)
		}
		if !got[f2.EventID] {
			t.Errorf("F2: its own project's kept role-marked send (%s) never reached the socket", f2.EventID)
		}
		if !got[ownForward.EventID] {
			t.Errorf("its own project's role-lane forward (%s) never reached the socket", ownForward.EventID)
		}
		requireWithheld(t, rig, session, 2)
	})
}

// publishInHouseRole publishes a message to role through the shared listener with no hold, as
// another project's in-house sender does, which forwards it to the claim's holder.
func publishInHouseRole(t *testing.T, rig *scopeRig, role string) {
	t.Helper()
	subject := contracts.RoleSubject(contracts.RoleProject(role), role)
	recorder := httptest.NewRecorder()
	rig.owner.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(
		fmt.Sprintf(`{"topic":%q,"message":"for the role's holder","source":"agent","source_session":"ses_scope_sender"}`, subject))))
	if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
		t.Fatalf("the publish to %s: status %d (%s), want it taken", subject, recorder.Code, recorder.Body.String())
	}
}
