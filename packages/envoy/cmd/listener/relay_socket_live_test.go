//go:build natslive

package main

// Two listener processes use their rendered edge grants against the hub's NATS image.
// A Dispatch stand-in answers the personal bearer lookup for both processes.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// relayLiveProject is the project both replicas serve, and the one every token lists.
	relayLiveProject = "PRIV"
	// relayLiveA and relayLiveB are the two replicas' machine ids, and relayLiveDispatch
	// Dispatch's.
	relayLiveA        = "edge-a"
	relayLiveB        = "edge-b"
	relayLiveDispatch = "edge-dispatch"
	// relayLiveCheck is the sockets' check interval the binary is built with.
	relayLiveCheck      = time.Second
	relayLiveCloseBound = 3 * relayLiveCheck
)

type relayLiveRig struct {
	edgeLiveHub
	tokens *relayTestDispatch
	a, b   *listenerProcess
}

func newRelayLiveRig(t *testing.T) *relayLiveRig {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", "-X main.relaySocketCheckBuild=" + relayLiveCheck.String()},
	})

	grants := map[string]natsgrant.Permissions{relayLiveDispatch: natsgrant.Dispatch(relayLiveDispatch)}
	for _, machineID := range []string{relayLiveA, relayLiveB} {
		grant, err := natsgrant.Edge(machineID)
		if err != nil {
			t.Fatalf("render the grant of replica %s: %v", machineID, err)
		}
		grants[machineID] = grant
	}
	rig := &relayLiveRig{
		edgeLiveHub: startEdgeLiveHub(t, grants, relayLiveDispatch, bus.ListenerBuckets()),
		tokens:      newRelayTestDispatch(t),
	}

	start := func(machineID string) *listenerProcess {
		return startEdgeListenerProcess(t, binary, rig.uri, machineID, rig.tokens.server.URL, bus.NkeySeedEnvVar+"="+rig.seeds[machineID])
	}
	rig.a, rig.b = start(relayLiveA), start(relayLiveB)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("replica A's output:\n%s", rig.a.Output.String())
			t.Logf("replica B's output:\n%s", rig.b.Output.String())
		}
	})
	rig.a.waitHealthy(t)
	rig.b.waitHealthy(t)
	return rig
}

// requireNoViolation fails the row naming every permissions violation the server logged, as kind
// and subject.
func (r *relayLiveRig) requireNoViolation(t *testing.T) {
	t.Helper()
	if found := r.violations(t); len(found) > 0 {
		t.Fatalf("the server refused %d requests under the rendered grants: %q", len(found), found)
	}
}

const (
	relayLivePerson      = "ada@example.com"
	relayLiveOtherPerson = "bob@example.com"
)

type relayLiveSession struct {
	id    string
	token string
}

func (r *relayLiveRig) mint(id, owner string, projects ...string) *relayLiveSession {
	return &relayLiveSession{id: id, token: r.tokens.mint(id, owner, projects...)}
}

// call sends a request through the real listener's HTTP stack.
func (r *relayLiveRig) call(t *testing.T, s *relayLiveSession, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(edge.port)+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", bearerPrefix+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

// register registers s on replica A with token at epoch, so A holds its consumer and relays it. It
// advertises the delivery modes of a session whose conversation takes messages (deliveryModes), as
// a plugin does once something writes into its conversation: a probed session that advertises none
// answers a plain send no_receiver (sendHandler), and these rows want connected.
func (r *relayLiveRig) register(t *testing.T, s *relayLiveSession, token, epoch string) {
	t.Helper()
	body, err := json.Marshal(deliveryModes(map[string]any{
		"session_id":      s.id,
		"self_subscribed": true,
		"topics":          []string{},
		"delivery":        map[string]any{"consumer": true, "epoch": epoch},
	}))
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", s.id, err)
	}
	if status, answer := r.call(t, s, r.a, token, http.MethodPost, "/v1/interests/subscribe", string(body)); status != http.StatusOK {
		t.Fatalf("the registration of %s on A was answered %d %s", s.id, status, answer)
	}
}

// dial opens s's relay socket on replica edge with token, answering the socket, nil when the
// upgrade was refused, and the upgrade's response.
func (r *relayLiveRig) dial(t *testing.T, s *relayLiveSession, edge *listenerProcess, token string) (*relaySocketClient, *http.Response, error) {
	t.Helper()
	origin := "127.0.0.1:" + strconv.Itoa(edge.port)
	header := http.Header{"Authorization": {bearerPrefix + token}}
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 10 * time.Second}
	conn, response, err := dialer.Dial("ws://"+origin+relaySocketPath(s.id), header)
	if err != nil {
		return nil, response, err
	}
	return startRelaySocketClient(t, conn), response, nil
}

// open opens s's socket on replica B with token and subscribes its relay subject, as the client
// does, returning once a ping sent after the sub has its pong: once the subscription is held.
func (r *relayLiveRig) open(t *testing.T, s *relayLiveSession, token string) *relaySocketClient {
	t.Helper()
	client, response, err := r.dial(t, s, r.b, token)
	if err != nil {
		t.Fatalf("open the relay socket of %s on B: %v (%s)", s.id, err, describeUpgrade(response))
	}
	client.sub(1, bus.DeliverSubject(s.id))
	client.ping()
	select {
	case <-client.pongs:
	case err := <-client.closed:
		t.Fatalf("the socket of %s closed before its first pong: %v", s.id, err)
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the socket of %s answered no ping in time", s.id)
	}
	return client
}

// publish stores a message to s's agent subject as Dispatch's user, and answers it.
func (r *relayLiveRig) publish(t *testing.T, session string) contracts.Envelope {
	t.Helper()
	subject := contracts.LegacyAgentSubject(session)
	item := listenerTestEnvelope(subject, "relay-live-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if _, err := r.dispatch.JS().Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store a message to %s: %v", session, err)
	}
	return item
}

// envelopeOf is the envelope a msg frame carries.
func envelopeOf(t *testing.T, frame relayFrameRead) contracts.Envelope {
	t.Helper()
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want a msg", frame.raw)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(frame.data(t), &item); err != nil {
		t.Fatalf("the frame %s carries no envelope: %v", frame.raw, err)
	}
	return item
}

// answer answers a msg frame received and then done, as a session that wrote it does.
func answer(client *relaySocketClient, frame relayFrameRead) {
	client.pub(frame.Reply, relayReplyReceived)
	client.pub(frame.Reply, relayReplyDone)
}

// requireClosed waits up to within for the server to close client with code and reason, passing
// over the frames it sends meanwhile, and answers when the close arrived; what names the change
// the close follows, which a failure repeats.
func requireClosed(t *testing.T, client *relaySocketClient, within time.Duration, code int, reason, what string) time.Time {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case err := <-client.closed:
			var closed *websocket.CloseError
			if !errors.As(err, &closed) {
				t.Fatalf("%s: the socket ended with %v, not a close frame", what, err)
			}
			if closed.Code != code || closed.Text != reason {
				t.Fatalf("%s: the socket closed %d %q, want %d %q", what, closed.Code, closed.Text, code, reason)
			}
			return time.Now()
		case <-client.frames:
		case <-deadline:
			t.Fatalf("%s: the socket was still open %s later, want it closed %d %q", what, within, code, reason)
			return time.Time{}
		}
	}
}

// Open before registering. A sends on the backend subject; B keeps the one-token wire
// subject and publishes the receipt back to A.
func TestARelaySocketCarriesFramesAndReceiptsUnderTheEdgeGrant(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t)
	s := rig.mint("ses_live_carried", relayLivePerson, relayLiveProject)
	client := rig.open(t, s, s.token)
	rig.register(t, s, s.token, "epoch-1")

	sent := rig.publish(t, s.id)
	frame := client.next(15 * time.Second)
	if got := envelopeOf(t, frame); got.EventID != sent.EventID || frame.sid(t) != 1 || frame.Subject != bus.DeliverSubject(s.id) {
		t.Fatalf("the socket sent %s, want the message %s under sid 1", frame.raw, sent.EventID)
	}
	if !strings.HasPrefix(frame.Reply, bus.RelayReplyPrefix) {
		t.Fatalf("the frame's receipt subject is %q, want one under %s", frame.Reply, bus.RelayReplyPrefix)
	}
	answer(client, frame)
	answered := time.Now()

	until := answered.Add(bus.SessionConsumerAckWait + 5*time.Second)
	for time.Now().Before(until) {
		select {
		case again := <-client.frames:
			t.Fatalf("the message %s was sent again %s after it was answered done: %s", sent.EventID, time.Since(answered).Round(time.Millisecond), again.raw)
		case err := <-client.closed:
			t.Fatalf("the socket closed while checking that its receipt stopped redelivery: %v", err)
		case <-time.After(time.Until(until)):
		}
	}
	rig.requireNoViolation(t)
}

// Row 2: a sub to another session's relay subject and to the session's own agent-stream control
// subject are each answered subject_not_granted, so a frame published to the other session never
// reaches the socket, and a pub to a receipt subject the socket never forwarded is
// publish_not_granted. Control: the subject check removed; B subscribes the other session's relay
// subject, and the row fails naming the frame that reached the socket.
func TestARelaySocketRefusesAnotherSessionsSubjects(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t)
	s := rig.mint("ses_live_refused", relayLivePerson, relayLiveProject)
	const other = "ses_live_someone_else"
	client := rig.open(t, s, s.token)

	for sid, subject := range map[int]string{2: bus.DeliverSubject(other), 3: "agentstream." + s.id + ".control", 4: socketTestSubject(s.id)} {
		client.sub(sid, subject)
		select {
		case frame := <-client.frames:
			if frame.Op != "err" || frame.Code != relayErrSubjectNotGranted || frame.sid(t) != int64(sid) {
				t.Fatalf("a sub to %s was answered %s, want err %s for sid %d", subject, frame.raw, relayErrSubjectNotGranted, sid)
			}
		case <-time.After(listenerWaitBound(t)):
			t.Errorf("a sub to %s was answered nothing in time, want err %s", subject, relayErrSubjectNotGranted)
		}
	}
	peer := rig.mint(other, relayLivePerson, relayLiveProject)
	peerClient := rig.open(t, peer, peer.token)
	rig.register(t, peer, peer.token, "epoch-1")
	sent := rig.publish(t, peer.id)
	frame := peerClient.next(listenerWaitBound(t))
	if got := envelopeOf(t, frame); got.EventID != sent.EventID {
		t.Fatalf("the control socket got %s, want %s", got.EventID, sent.EventID)
	}
	answer(peerClient, frame)
	client.none(time.Second, "a frame on the other session's backend subject")

	client.pub(bus.RelayReplyPrefix+"never.forwarded", relayReplyDone)
	if frame := client.next(5 * time.Second); frame.Op != "err" || frame.Code != relayErrPublishNotGranted {
		t.Fatalf("a pub to a receipt subject never forwarded was answered %s, want err %s", frame.raw, relayErrPublishNotGranted)
	}
	rig.requireNoViolation(t)
}

// Row 3: a send to S from a second session makes A probe S's relay subject, which B's socket
// subscribes; the send reads S connected, and the client is sent the message and no probe frame.
// The probe's reply is A's inbox, under the edge machine's inbox prefix and no relay receipt, so
// forward's filters of the probe's header and of the stray reply each keep it from the client:
// the control that makes the row fail is both removed ("the socket forwarded the connection
// probe"); either alone removed, the other stops the probe and the row passes. Its second half is
// its own control: the socket closed first, and a send reads S stopped once B's unsubscribe has
// reached the server, within 10 s.
func TestAProbeOfASocketSessionReadsConnected(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t)
	s := rig.mint("ses_live_probed", relayLivePerson, relayLiveProject)
	sender := rig.mint("ses_live_sender", relayLivePerson, relayLiveProject)
	client := rig.open(t, s, s.token)
	rig.register(t, s, s.token, "epoch-1")
	rig.register(t, sender, sender.token, "epoch-1")

	send := func() string {
		t.Helper()
		status, body := rig.call(t, sender, rig.a, sender.token, http.MethodPost, "/v1/messages/send",
			`{"target_session":"`+s.id+`","source_session":"`+sender.id+`","source":"agent","message":"are you there?"}`)
		if status != http.StatusOK {
			t.Fatalf("the send to %s was answered %d %s", s.id, status, body)
		}
		var answer struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("decode the send's answer %s: %v", body, err)
		}
		return answer.State
	}
	if state := send(); state != sessionStateConnected {
		t.Fatalf("a send to %s, whose socket subscribes its relay subject, read %q, want %q", s.id, state, sessionStateConnected)
	}
	frame := client.next(15 * time.Second)
	if _, probe := frame.Headers[bus.ConnectionProbeHeader]; probe {
		t.Fatalf("the socket forwarded the connection probe: %s", frame.raw)
	}
	if item := envelopeOf(t, frame); item.PayloadSummary != "are you there?" {
		t.Fatalf("the socket sent %s, want the message the send stored", frame.raw)
	}
	answer(client, frame)
	client.none(2*time.Second, "after the message")

	if err := client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second)); err != nil {
		t.Fatalf("close the socket: %v", err)
	}
	<-client.closed
	var state string
	if !testwait.Holds(listenerWaitBound(t), 200*time.Millisecond, func() bool {
		state = send()
		return state == sessionStateStopped
	}) {
		t.Fatalf("a send to %s, whose socket closed, read %q for the time it was given, want %q", s.id, state, sessionStateStopped)
	}
	rig.requireNoViolation(t)
}

func TestAnOpenSocketStopsAtTheDispatchAnswerDeadlineAndReopensWithTheSameBearer(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t)
	s := rig.mint("ses_live_expired", relayLivePerson, relayLiveProject)
	opened := time.Now()
	client := rig.open(t, s, s.token)
	rig.register(t, s, s.token, "epoch-1")
	held := rig.publish(t, s.id)
	if got := envelopeOf(t, client.next(15*time.Second)); got.EventID != held.EventID {
		t.Fatalf("the socket sent %s, want held event %s", got.EventID, held.EventID)
	}
	outage := time.Now()
	rig.tokens.refuse(s.token, http.StatusServiceUnavailable)
	if _, response, err := rig.dial(t, s, rig.b, s.token); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade without a Dispatch answer = %v (%s), want 503", err, describeUpgrade(response))
	}
	closed := requireClosed(t, client, agenttoken.AnswerLife+relayLiveCloseBound, websocket.CloseTryAgainLater, "agent_token_unanswered", "Dispatch stopped answering")
	if closed.Before(opened.Add(agenttoken.AnswerLife-time.Millisecond)) || closed.After(outage.Add(agenttoken.AnswerLife+relayLiveCloseBound)) {
		t.Fatalf("deadline close at %s after the upgrade started, %s after the outage", closed.Sub(opened), closed.Sub(outage))
	}
	after := rig.publish(t, s.id)
	rig.tokens.answer(s.token, edgeTokenAnswer{Kind: "agent", Owner: relayLivePerson, TokenID: "token-" + s.id, Projects: []string{relayLiveProject}})
	reopened := rig.open(t, s, s.token)
	rig.register(t, s, s.token, "epoch-2")
	seen := map[string]bool{}
	deadline := time.Now().Add(listenerWaitBound(t))
	for !seen[held.EventID] || !seen[after.EventID] {
		frame := reopened.next(time.Until(deadline))
		seen[envelopeOf(t, frame).EventID] = true
		answer(reopened, frame)
	}
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesWhenDispatchRevokesItsBearer(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t)
	s := rig.mint("ses_live_revoked", relayLivePerson, relayLiveProject)
	client := rig.open(t, s, s.token)
	rig.register(t, s, s.token, "epoch-1")
	rig.tokens.refuse(s.token, http.StatusUnauthorized)
	requireClosed(t, client, relayLiveCloseBound, 4403, "credential_refused", "Dispatch revoked the bearer")
	_, response, err := rig.dial(t, s, rig.b, s.token)
	refusal := describeUpgrade(response)
	if err == nil || response == nil || response.StatusCode != http.StatusForbidden || !strings.Contains(refusal, `"reason":"agent_token_refused"`) {
		t.Fatalf("an upgrade with the revoked bearer = %v (%s), want 403 agent_token_refused", err, refusal)
	}
	newBearer := testAgentToken()
	rig.tokens.answer(newBearer, edgeTokenAnswer{Kind: "agent", Owner: relayLivePerson, TokenID: "replacement", Projects: []string{relayLiveProject}})
	if _, response, err := rig.dial(t, s, rig.b, newBearer); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("a replacement bearer for the old session = %v (%s), want 403", err, describeUpgrade(response))
	}
	rig.requireNoViolation(t)
}

func TestAnOpenSocketClosesWhenDispatchChangesItsProjects(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t)
	kept := rig.mint("ses_live_kept", relayLiveOtherPerson, relayLiveProject)
	keptClient := rig.open(t, kept, kept.token)
	rig.register(t, kept, kept.token, "epoch-1")
	for _, row := range []struct {
		id            string
		before, after []string
	}{
		{"ses_live_shrinks", []string{relayLiveProject, "OTHER"}, []string{"OTHER"}},
		{"ses_live_grows", []string{relayLiveProject}, []string{relayLiveProject, "OTHER"}},
		{"ses_live_no_projects", []string{relayLiveProject}, []string{}},
	} {
		t.Run(row.id, func(t *testing.T) {
			s := rig.mint(row.id, relayLivePerson, row.before...)
			client := rig.open(t, s, s.token)
			rig.register(t, s, s.token, "epoch-1")
			rig.tokens.answer(s.token, edgeTokenAnswer{Kind: "agent", Owner: relayLivePerson, TokenID: "token-" + s.id, Projects: row.after})
			requireClosed(t, client, relayLiveCloseBound, 4403, "credential_refused", "Dispatch changed the bearer scope")
		})
	}
	sent := rig.publish(t, kept.id)
	frame := keptClient.next(listenerWaitBound(t))
	if got := envelopeOf(t, frame); got.EventID != sent.EventID {
		t.Fatalf("unchanged bearer got %s, want %s", got.EventID, sent.EventID)
	}
	answer(keptClient, frame)
	rig.requireNoViolation(t)
}

func TestAnEdgeRelaySocketRefusesABrokerCredential(t *testing.T) {
	t.Parallel()
	rig := newRelayLiveRig(t)
	s := rig.mint("ses_live_broker_refused", relayLivePerson, relayLiveProject)
	if _, response, err := rig.dial(t, s, rig.b, "broker-access-token"); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized || !strings.Contains(describeUpgrade(response), "agent_token_required") {
		t.Fatalf("broker bearer upgrade = %v (%s), want 401 agent_token_required", err, describeUpgrade(response))
	}
	rig.open(t, s, s.token)
}
