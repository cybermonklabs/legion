//go:build natslive

package main

// edge_session_bound_rig_test.go is the rig of the shared listener's hold of an edge-forwarded
// session: the in-process hub with the real auth service
// in front of it (startEdgeAgentHub), a stand-in Dispatch, and shared listeners started from their
// settings as processes of this build. No edge listener runs: the test is the edge. It forwards a
// request as the edge does, with the edge's projected platform token as its bearer and the
// caller's agent token in Envoy-Agent-Token, and it opens the edge's session connection itself,
// with the edge-session credential the auth service admits (natscred.EdgeSession), which is
// granted the session's relay subject spelled with the token it presents and nothing else.

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

// boundRig is one deployment of shared listeners on one hub, and the edge's hop token.
type boundRig struct {
	binary   string
	dispatch *edgeAgentDispatch
	hub      *edgeAgentHub
	hop      edgeAgentHop
	hopToken string
	client   *edgeAgentClient
	// private is set on a rig whose deployment marks projects private (newPrivateBoundRig): its
	// shared listeners connect as the hub's static users that read them (natsURLOf).
	private bool
}

// newBoundRig starts the hub, listing a listener entry for each of shared and the edge-session
// entry of edgeAgentMachineA, and the stand-in Dispatch; no listener runs yet (startShared).
func newBoundRig(t *testing.T, shared ...string) *boundRig {
	t.Helper()
	r := &boundRig{binary: cmdtest.Build(t, "envoy-listener"), dispatch: newEdgeAgentDispatch(t), hop: newEdgeAgentHop(t), client: newEdgeAgentClient()}
	r.hub = startEdgeAgentHub(t, r.dispatch, shared, []string{edgeAgentMachineA})
	r.hopToken = r.hop.token(t, edgeAgentAccount(edgeAgentMachineA))
	return r
}

// newPrivateBoundRig is newBoundRig for a deployment that marks each project of private private,
// naming its people (edgeAgentHub.markPrivate), before any listener starts: each of shared connects
// as the hub's static user whose grant reads envoy_private_projects and every project's private
// form (edgeAgentPrivateListener), as edgeAgentStack's shared listener does where a row marks
// projects private, so its view reads those projects private.
func newPrivateBoundRig(t *testing.T, private map[string][]string, shared ...string) *boundRig {
	t.Helper()
	r := &boundRig{binary: cmdtest.Build(t, "envoy-listener"), dispatch: newEdgeAgentDispatch(t), hop: newEdgeAgentHop(t), client: newEdgeAgentClient(), private: true}
	static := make([]testnats.StaticUser, len(shared))
	for i, machine := range shared {
		static[i] = edgeAgentPrivateListener(machine)
	}
	r.hub = startEdgeAgentHub(t, r.dispatch, nil, []string{edgeAgentMachineA}, static...)
	for _, project := range slices.Sorted(maps.Keys(private)) {
		r.hub.markPrivate(t, project, private[project]...)
	}
	r.hopToken = r.hop.token(t, edgeAgentAccount(edgeAgentMachineA))
	return r
}

// natsURLOf is the hub's URL machine's shared listener connects to: with its static user's name
// and password on a private rig (privateRigUser), and bare otherwise, where it presents its
// platform token to the auth service. A proxy of it (testnats.StartProxy) keeps the credentials.
func (r *boundRig) natsURLOf(t *testing.T, machine string) string {
	t.Helper()
	if r.private {
		return privateRigUser(t, r.hub.url, machine)
	}
	return r.hub.url
}

// startShared starts machine's shared listener on natsURL (natsURLOf, or a proxy of it), with the
// shared token and the edge hop's settings, and waits for it to serve.
func (r *boundRig) startShared(t *testing.T, machine, natsURL string) *listenerProcess {
	t.Helper()
	return r.startSharedOn(t, cmdtest.HoldPort(t), machine, natsURL)
}

// startSharedOn is startShared on held, a port the caller held first because a setting of extra,
// added to the listener's environment, names it (ENVOY_PUBLIC_URL).
func (r *boundRig) startSharedOn(t *testing.T, held *cmdtest.HeldPort, machine, natsURL string, extra ...string) *listenerProcess {
	t.Helper()
	credential := []string{"NATS_URLS=" + natsURL, bus.ServiceTokenFileEnvVar + "=" + r.hub.tokens[machine]}
	if r.private {
		credential = []string{"NATS_URLS=" + natsURL}
	}
	process := startEdgeAgentProcessOn(t, held, r.binary, "the shared listener "+machine, machine,
		slices.Concat(credential, []string{"ENVOY_API_TOKEN=" + listenerTestToken}, r.hop.env(r.dispatch, edgeAgentMachineA), extra)...)
	awaitReadyz(t, process)
	return process
}

// forwarded is the header of a request the edge forwards with credential's agent token.
func (r *boundRig) forwarded(credential edgeAgentCredential) http.Header {
	return http.Header{"Authorization": {"Bearer " + r.hopToken}, listenerwire.AgentTokenHeader: {credential.token}}
}

// edge sends method path with body to the listener as the edge forwards credential's request.
func (r *boundRig) edge(t *testing.T, listener *listenerProcess, credential edgeAgentCredential, method, path, body string) (int, string) {
	t.Helper()
	status, _, answer := r.client.call(t, listener.port, method, path, body, r.forwarded(credential))
	return status, answer
}

// inHouse sends method path with body to the listener on the shared token.
func (r *boundRig) inHouse(t *testing.T, listener *listenerProcess, method, path, body string) (int, string) {
	t.Helper()
	status, _, answer := r.client.call(t, listener.port, method, path, body, bearer(listenerTestToken))
	return status, answer
}

// register registers session through the edge with credential at epoch, following topics.
func (r *boundRig) register(t *testing.T, listener *listenerProcess, credential edgeAgentCredential, session, epoch string, topics ...string) (int, string) {
	t.Helper()
	return r.edge(t, listener, credential, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, epoch, topics...))
}

// mustRegister is register, failing the test unless it is answered 200.
func (r *boundRig) mustRegister(t *testing.T, listener *listenerProcess, credential edgeAgentCredential, session, epoch string, topics ...string) string {
	t.Helper()
	status, body := r.register(t, listener, credential, session, epoch, topics...)
	if status != http.StatusOK {
		t.Fatalf("the edge-forwarded registration of %s with token %s was answered %d %s", session, credential.id, status, body)
	}
	return body
}

// mustRegisterInHouse registers session on the shared token at epoch, following topics.
func (r *boundRig) mustRegisterInHouse(t *testing.T, listener *listenerProcess, session, epoch string, topics ...string) {
	t.Helper()
	if status, body := r.inHouse(t, listener, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, epoch, topics...)); status != http.StatusOK {
		t.Fatalf("the in-house registration of %s was answered %d %s", session, status, body)
	}
}

// check sends the edge's check of session with credential.
func (r *boundRig) check(t *testing.T, listener *listenerProcess, credential edgeAgentCredential, session string) (int, string) {
	t.Helper()
	return r.edge(t, listener, credential, http.MethodPost, "/v1/sessions/"+session+"/edge-check", "")
}

// requireServed fails the test unless credential's check of session is answered 200 while the
// session's record is bound to credential's token: the token's next request on the session is
// served. The check answers by its status alone (edgeCheckHandler), which is 200 for an id with
// no record too, so the record's binding is read from the bucket (requireBoundTo).
func (r *boundRig) requireServed(t *testing.T, listener *listenerProcess, credential edgeAgentCredential, session, after string) {
	t.Helper()
	if status, body := r.check(t, listener, credential, session); status != http.StatusOK {
		t.Errorf("%s: token %s's next request on session %s was answered %d %s, want 200", after, credential.id, session, status, strings.TrimSpace(body))
	}
	r.requireBoundTo(t, session, credential, after)
}

// requireNotBound fails the test unless status and body are the 403 session_not_bound.
func requireNotBound(t *testing.T, status int, body, asked string) {
	t.Helper()
	requireEdgeRefusalReason(t, status, body, http.StatusForbidden, "session_not_bound", asked)
}

// record is sessionID's record as the session bucket holds it, read by the hub's admin, and
// whether the bucket holds one: only a key the bucket holds no record of is none
// (nats.ErrKeyNotFound), and a read that fails or a record this build does not read as the
// session's registration fails the test, so no "left no record" row passes on a failed read.
func (r *boundRig) record(t *testing.T, sessionID string) (session.SessionEntry, bool) {
	t.Helper()
	entry, _, found := r.recordAt(t, sessionID)
	return entry, found
}

// recordAt is record with the revision the bucket holds the record at, both from one read.
func (r *boundRig) recordAt(t *testing.T, sessionID string) (session.SessionEntry, uint64, bool) {
	t.Helper()
	kv, err := r.hub.js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket as the hub's admin: %v", err)
	}
	stored, err := kv.Get(sessionID)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return session.SessionEntry{}, 0, false
	}
	if err != nil {
		t.Fatalf("read the record of %s as the hub's admin: %v", sessionID, err)
	}
	entry, err := session.DecodeEntry(sessionID, stored.Value())
	if err != nil {
		t.Fatalf("decode the record of %s as its registration: %v", sessionID, err)
	}
	return entry, stored.Revision(), true
}

// revisionOf is the revision the session bucket holds sessionID's newest record at, read by the
// hub's admin; a key the bucket holds no record of fails the test.
func (r *boundRig) revisionOf(t *testing.T, sessionID string) uint64 {
	t.Helper()
	_, revision, found := r.recordAt(t, sessionID)
	if !found {
		t.Fatalf("the session bucket holds no record of %s", sessionID)
	}
	return revision
}

// knownPrincipalOf is the principal sessionID's known-session record names, and whether it names
// one recorded, as the hub's admin reads the record.
func (r *boundRig) knownPrincipalOf(t *testing.T, sessionID string) (string, bool) {
	t.Helper()
	kv, err := r.hub.js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket as the hub's admin: %v", err)
	}
	stored, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read the known-session record of %s: %v", sessionID, err)
	}
	var record struct {
		Principal string `json:"principal"`
		Recorded  bool   `json:"principal_recorded"`
	}
	if err := json.Unmarshal(stored.Value(), &record); err != nil {
		t.Fatalf("decode the known-session record of %s: %v", sessionID, err)
	}
	return record.Principal, record.Recorded
}

// interestTopics is the topics sessionID's interest row holds, read by the hub's admin.
func (r *boundRig) interestTopics(t *testing.T, sessionID string) []string {
	t.Helper()
	interests, err := r.hub.js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	row, err := interests.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row: %v", sessionID, err)
	}
	var stored struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(row.Value(), &stored); err != nil {
		t.Fatalf("decode %s's interest row: %v", sessionID, err)
	}
	return stored.Topics
}

// asyncAnswer is the answer to one request a test sends while it holds something of
// it.
type asyncAnswer struct {
	status int
	body   string
	err    error
}

// registerAsync sends the registration of sessionID at epoch, following topics, through the
// listener as the edge forwards credential's request, and answers on the channel it returns.
func (r *boundRig) registerAsync(t *testing.T, listener *listenerProcess, credential edgeAgentCredential, sessionID, epoch string, topics ...string) <-chan asyncAnswer {
	t.Helper()
	return r.sendAsync(t, listener, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, epoch, topics...), r.forwarded(credential))
}

// sendAsync sends method path with body and header to the listener, and answers on the channel it
// returns.
func (r *boundRig) sendAsync(t *testing.T, listener *listenerProcess, method, path, body string, header http.Header) <-chan asyncAnswer {
	t.Helper()
	answered := make(chan asyncAnswer, 1)
	ctx := testwait.Context(t)
	go func() {
		status, _, answer, err := r.client.send(ctx, listener.port, method, path, body, header)
		answered <- asyncAnswer{status: status, body: answer, err: err}
	}()
	return answered
}

// awaitAnswer waits for the answer sendAsync sends, failing the test past the listener's wait.
func awaitAnswer(t *testing.T, answered <-chan asyncAnswer, what string) asyncAnswer {
	t.Helper()
	select {
	case answer := <-answered:
		if answer.err != nil {
			t.Fatalf("%s got no answer: %v", what, answer.err)
		}
		return answer
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("%s was never answered", what)
		return asyncAnswer{}
	}
}

// awaitHeld waits until held holds back a publish, failing the test past the listener's wait.
func awaitHeld(t *testing.T, held *testnats.Withheld, what string) {
	t.Helper()
	select {
	case <-held.Held():
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("%s never reached the proxy", what)
	}
}

// requireBoundTo fails the test unless session's record names credential's token, its person and
// an answer's time.
func (r *boundRig) requireBoundTo(t *testing.T, session string, credential edgeAgentCredential, after string) session.SessionEntry {
	t.Helper()
	entry, found := r.record(t, session)
	if !found || !entry.BoundTo(credential.id) || entry.Edge.Owner() != credential.owner || entry.Edge.CheckedAt() == 0 {
		t.Errorf("%s: session %s's record (found %v) names token %q, owner %q, checked at %d, want token %s and owner %s",
			after, session, found, entry.Edge.Token(), entry.Edge.Owner(), entry.Edge.CheckedAt(), credential.id, credential.owner)
	}
	return entry
}

// requireUnbound fails the test unless session's record stands and names no token.
func (r *boundRig) requireUnbound(t *testing.T, session, after string) {
	t.Helper()
	entry, found := r.record(t, session)
	if !found || entry.Edge != nil {
		t.Errorf("%s: session %s's record (found %v) names token %q, owner %q, checked at %d, want a record naming none",
			after, session, found, entry.Edge.Token(), entry.Edge.Owner(), entry.Edge.CheckedAt())
	}
}

// boundFrame is one message an edge connection or a tap received: the subject, the event id of
// the envelope it carries, and whether it is the connection probe.
type boundFrame struct {
	subject, eventID string
	probe            bool
}

// frameTap takes the messages one connection receives on one subject, answering each frame's
// receipt received and done, and each probe done, as a session's client does. violations is each
// permissions violation the server reported on the connection, which none may have (edgeConn).
type frameTap struct {
	mu         sync.Mutex
	frames     []boundFrame
	violations []string
}

func (f *frameTap) take(conn *natsgo.Conn) natsgo.MsgHandler {
	return func(msg *natsgo.Msg) {
		frame := f.record(msg)
		if msg.Reply == "" {
			return
		}
		if !frame.probe {
			_ = conn.Publish(msg.Reply, []byte(relayReplyReceived))
		}
		_ = conn.Publish(msg.Reply, []byte(relayReplyDone))
	}
}

// record keeps msg among the frames the tap took.
func (f *frameTap) record(msg *natsgo.Msg) boundFrame {
	frame := boundFrame{subject: msg.Subject, probe: msg.Header.Get(bus.ConnectionProbeHeader) != ""}
	var item contracts.Envelope
	if !frame.probe && json.Unmarshal(msg.Data, &item) == nil {
		frame.eventID = item.EventID
	}
	f.mu.Lock()
	f.frames = append(f.frames, frame)
	f.mu.Unlock()
	return frame
}

// received is every message the tap took.
func (f *frameTap) received() []boundFrame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.frames)
}

// count is how many frames of eventID the tap took.
func (f *frameTap) count(eventID string) int {
	n := 0
	for _, frame := range f.received() {
		if frame.eventID == eventID {
			n++
		}
	}
	return n
}

// await waits until the tap has taken a frame of each of eventIDs.
func (f *frameTap) await(t *testing.T, what string, eventIDs ...string) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		var missing []string
		for _, eventID := range eventIDs {
			if f.count(eventID) == 0 {
				missing = append(missing, eventID)
			}
		}
		return missing, len(missing) == 0
	})
}

// edgeConn opens the edge's session connection of session for credential, through the auth
// service with the edge-session credential, and subscribes the session's relay subject spelled
// with credential's token (bus.EdgeDeliverSubject), the one subject its grant holds. It
// reconnects as the edge's does, so a user that reaches the end of its life is decided again.
// The test fails at its end if the server reported a permissions violation on the connection: a
// subscribe or a receipt the grant does not hold.
func (r *boundRig) edgeConn(t *testing.T, credential edgeAgentCredential, session string) *frameTap {
	t.Helper()
	tap := &frameTap{}
	reader := natscred.ServiceFile(r.hub.tokens[edgeAgentMachineA], bus.ServiceTokenFileEnvVar)
	conn, err := natsgo.Connect(r.hub.url, natscred.EdgeSession(session, credential.token, reader),
		natsgo.Name("edge session "+session+" of token "+credential.id),
		natsgo.MaxReconnects(-1), natsgo.ReconnectWait(50*time.Millisecond),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			if !errors.Is(err, natsgo.ErrPermissionViolation) {
				return
			}
			tap.mu.Lock()
			tap.violations = append(tap.violations, err.Error())
			tap.mu.Unlock()
		}))
	if err != nil {
		t.Fatalf("open the edge connection of session %s with token %s: %v", session, credential.id, err)
	}
	t.Cleanup(func() {
		conn.Close()
		tap.mu.Lock()
		defer tap.mu.Unlock()
		if len(tap.violations) > 0 {
			t.Errorf("the edge connection of session %s with token %s met permissions violations: %v", session, credential.id, tap.violations)
		}
	})
	if _, err := conn.Subscribe(relayFrameSubject(t, credential, session), tap.take(conn)); err != nil {
		t.Fatalf("subscribe the edge connection of session %s with token %s: %v", session, credential.id, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the edge connection of session %s with token %s: %v", session, credential.id, err)
	}
	return tap
}

// tapPlain subscribes session's plain relay subject (bus.DeliverSubject) on the hub's admin
// connection, which an in-house session's client holds, answering each frame as it does.
func (r *boundRig) tapPlain(t *testing.T, session string) *frameTap {
	t.Helper()
	tap := &frameTap{}
	sub, err := r.hub.admin.Subscribe(bus.DeliverSubject(session), tap.take(r.hub.admin))
	if err != nil {
		t.Fatalf("subscribe %s's plain relay subject: %v", session, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := r.hub.admin.Flush(); err != nil {
		t.Fatalf("flush the admin's subscription: %v", err)
	}
	return tap
}

// listen subscribes credential's session's relay subject (relayFrameSubject) on the hub's admin
// connection, a static user's that no auth service decides again and no user life ends, and
// answers each frame received and done (frameTap.take) where its reply is a receipt of that session
// under that token (edgeReceiptOf), as the edge's socket hands a frame to its client and the client
// answers it; a probe or any other message it takes and answers nothing, as the edge passes such a
// message over. So it hears what the relay sends the session for as long as the test runs, with an
// edge connection open or none, and the relay, answered, sends on while the record's answer is
// live, rather than stopping once the session's frames in flight (relayEdgeInFlight) wait
// unanswered. Each frame it answers is acknowledged off the session's consumer, so no later
// socket of the session receives it; stop, which a row calls before it opens such a socket,
// unsubscribes it, so it answers nothing the relay sends after.
func (h *edgeAgentHub) listen(t *testing.T, credential edgeAgentCredential, session string) (tap *frameTap, stop func()) {
	t.Helper()
	tap = &frameTap{}
	answer := tap.take(h.admin)
	subject := relayFrameSubject(t, credential, session)
	sub, err := h.admin.Subscribe(subject, func(msg *natsgo.Msg) {
		if _, probe := msg.Header[bus.ConnectionProbeHeader]; probe || !edgeReceiptOf(msg.Reply, credential.id, session) {
			tap.record(msg)
			return
		}
		answer(msg)
	})
	if err != nil {
		t.Fatalf("subscribe %s on the hub's admin connection: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := h.admin.Flush(); err != nil {
		t.Fatalf("flush the admin's subscription to %s: %v", subject, err)
	}
	return tap, func() {
		_ = sub.Unsubscribe()
		if err := h.admin.Flush(); err != nil {
			t.Errorf("flush the admin's unsubscribe from %s: %v", subject, err)
		}
	}
}

// requireNone fails the test unless tap took none of eventIDs.
func requireNone(t *testing.T, tap *frameTap, what string, eventIDs ...string) {
	t.Helper()
	for _, eventID := range eventIDs {
		if n := tap.count(eventID); n > 0 {
			t.Errorf("%s received event %s %d times, want none", what, eventID, n)
		}
	}
}

// storeComment stores, as Dispatch's outbox publishes it, a comment on issue of project: an
// envelope from dispatch whose payload is the issue's comment.created event naming its project
// (issueEvent, comment), the one form of a Dispatch frame the limited-member rule passes to a
// session held to that project (dispatchFrameWithheld). It returns the envelope.
func (r *boundRig) storeComment(t *testing.T, project, issue string) contracts.Envelope {
	t.Helper()
	subject := contracts.DispatchIssueSubject(project, issue, "comment.created")
	item := newEnvelope("dispatch", subject, "comment.created")
	item.Payload = payloadJSON(t, struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: issueEvent(project, "comment.created", comment(project+"-1", "a comment on "+issue))})
	if _, err := r.hub.js.Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a comment on %s: %v", issue, err)
	}
	return item
}
