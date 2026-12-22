package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// This file is the listener's half of the check c-dispatch-role-route: Dispatch's sends for a
// route to a role, through the real Dispatch API and the real listener behind its real API auth,
// over one NATS and one Postgres (the cross-service rig of dispatch_resolution_test.go). Dispatch
// presents its own projected service-account token, which a local issuer mints and the listener
// verifies; the listener takes a send's role mark from that principal alone. The reply routes'
// rows are TestAReplyToARoleRouteAttemptComesFromTheRolesHolder in internal/dispatch/api.

const (
	// rigDispatchPrincipal is Dispatch's own service account, the principal the listener takes a
	// role mark from (ENVOY_DISPATCH_PRINCIPAL).
	rigDispatchPrincipal = "system:serviceaccount:dispatch:example-dispatch"
	// rigSharedToken is the listener's shared bearer, ENVOY_API_TOKEN.
	rigSharedToken = "listener-shared-token"
)

// roleRouteRig is the dispatchRig with the listener Dispatch calls behind apiAuth: the shared
// token, a projected-token verifier over a local issuer admitting Dispatch's account and one
// other service's, and broker tokens over a stub broker. Dispatch presents its account token from
// tokenFile. Every send that reaches the listener passes sends first.
type roleRouteRig struct {
	*dispatchRig
	issuer clusterIssuer
	// listener is the cold listener's /v1 behind apiAuth, as Dispatch reaches it, and url where
	// it is served.
	listener http.Handler
	url      string
	sends    *sendWatch
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
	// nats is the rig's own NATS account: testnats gives each subtest an account of its own, so
	// a session a row registers stands in on this one, where the rig's listeners are.
	nats string
}

// sendWatch stands in front of the listener's /v1 and records the answer of every POST
// /v1/messages/send, and runs, once, the step a row sets to happen after Dispatch resolved a
// send's target and before the send arrives.
type sendWatch struct {
	mu      sync.Mutex
	before  func()
	answers []watchedSend
}

type watchedSend struct {
	status int
	body   string
}

func (s *sendWatch) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/send" {
			next.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		before := s.before
		s.before = nil
		s.mu.Unlock()
		if before != nil {
			before()
		}
		recorder := httptest.NewRecorder()
		next.ServeHTTP(recorder, r)
		s.mu.Lock()
		s.answers = append(s.answers, watchedSend{status: recorder.Code, body: recorder.Body.String()})
		s.mu.Unlock()
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	})
}

// beforeNextSend sets the step the next send runs before it reaches the listener.
func (s *sendWatch) beforeNextSend(step func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = step
}

// answered is every send answer recorded so far.
func (s *sendWatch) answered() []watchedSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]watchedSend(nil), s.answers...)
}

func newRoleRouteRig(t *testing.T, configureRelay ...func(*sessionRelays)) *roleRouteRig {
	t.Helper()
	warm, cold, sessionClock := stillRouteListeners(t)
	deliveryLog := startListenerDelivery(t, warm, configureRelay...)
	useDispatchPrincipal(cold, rigDispatchPrincipal)

	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), cold.client.Conn, 1); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	issuer := newClusterIssuer(t)
	routes := http.NewServeMux()
	registerV1Routes(routes, cold, rigMachineID, listenerRigLogger(t, "cold listener"))
	listener := apiAuth(listenerAPIAuth{
		token:    rigSharedToken,
		verifier: issuer.verifier,
		accounts: []string{rigDispatchPrincipal, listenerListedSubject},
		brokers:  tokens,
		logger:   listenerRigLogger(t, "cold listener auth"),
	}, routes)
	sends := &sendWatch{}
	server := httptest.NewServer(sends.wrap(listener))
	t.Cleanup(server.Close)

	rig := &roleRouteRig{
		dispatchRig: &dispatchRig{warm: warm, cold: cold, database: migratedDispatchDatabase(t), deliveryLog: deliveryLog, sessionClock: sessionClock},
		issuer:      issuer, listener: listener, url: server.URL, sends: sends,
		broker: broker, caller: ciphertokentest.NewCaller(t), nats: testnats.URL(t),
	}
	tokenFile := accountTokenFile(t, issuer.token(t, rigDispatchPrincipal))
	rig.dispatch = roleRouteDispatchMux(t, rig.database, server.URL, warm.client, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, tokenFile)
	})
	return rig
}

// register registers sessionID through the warm listener on consumer delivery, with a stand-in of
// its own on the rig's NATS account taking its frames, as registerSession does; a registration of
// a session that ran before, the same id coming back, is one too.
func (rig *roleRouteRig) register(t *testing.T, sessionID, title string) *rigSession {
	t.Helper()
	standIn := startSessionStandIn(t, rig.nats, sessionID, answerDone)
	body, err := json.Marshal(map[string]any{
		"session_id": sessionID, "self_subscribed": true, "topics": []string{}, "title": title,
		"dir": "/test/" + sessionID, "capabilities": []string{"aside", "btw", "steer"},
		"delivery": map[string]any{"consumer": true, "epoch": "rig-" + id.New()},
	})
	if err != nil {
		t.Fatalf("marshal %s's registration: %v", sessionID, err)
	}
	recorder := httptest.NewRecorder()
	subscribeHandler(rig.warm, rigMachineID, listenerRigLogger(t, "warm listener")).
		ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"mode":"consumer"`) {
		t.Fatalf("register %s on consumer delivery: status %d %s", sessionID, recorder.Code, recorder.Body.String())
	}
	return &rigSession{id: sessionID, title: title, standIn: standIn}
}

// accountTokenFile writes token into a file of its own, as the kubelet projects Dispatch's
// service-account token, and returns its path.
func accountTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-account-token")
	rotateAccountToken(t, path, token)
	return path
}

// rotateAccountToken replaces the token in path at once, as the kubelet rewrites a projected
// token before it expires.
func rotateAccountToken(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the account token: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("replace the account token: %v", err)
	}
}

// roleRouteDispatchMux is the real Dispatch API over database, built as cmd/dispatch builds it,
// calling the listener at envoyURL with the credential configure gives it, and queueing a
// person's targeted message for a session no store of the listener's holds through publisher,
// with the outbox's relay of its delivery intents beside it (relayIntentsBeside).
func roleRouteDispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client, configure func(*dispatchapi.DepsInput),
) http.Handler {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	broker := events.NewBroker()
	caller := identity.HeaderIdentity{People: people}
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: caller, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input := dispatchapi.DepsInput{
		Store: database, Identity: caller, AgentTokens: tokens, ServerURL: "https://dispatch.example",
		EnvoyURL: envoyURL, Docs: documents, Events: broker, AgentPublisher: publisher,
	}
	configure(&input)
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := dispatchapi.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	relayIntentsBeside(t, database, broker, background)
	return mux
}

// rigMessage is a targeted message as Dispatch's create answers it, with its attempts, and the
// target the person sent it to, which names its attempts in the store (mentionTry).
type rigMessage struct {
	ID         string `json:"id"`
	Deliveries []struct {
		SessionID string  `json:"session_id"`
		State     string  `json:"state"`
		Error     *string `json:"error"`
	} `json:"deliveries"`
	target string
}

// requireNotKept fails the test unless answers is the listener's one answer to a send marked with
// role that kept nothing: 404, code role_not_kept (listenerwire.CodeRoleNotKept, spelled here so
// the row also runs against a listener that predates the code, and fails there on it), reason
// unclaimed, its error saying why.
func requireNotKept(t *testing.T, answers []watchedSend, role string) {
	t.Helper()
	var refusal struct {
		listenerwire.RoleRefusal
		Code string `json:"code"`
	}
	if len(answers) != 1 || json.Unmarshal([]byte(answers[0].body), &refusal) != nil ||
		answers[0].status != http.StatusNotFound || refusal.Code != "role_not_kept" || refusal.Reason != "unclaimed" ||
		!strings.Contains(refusal.Error, "nothing was kept, because the send names no source_session") {
		t.Fatalf("the listener answered %+v, want one 404 for role %s with code role_not_kept, reason unclaimed, saying nothing was kept because the send names no source_session",
			answers, role)
	}
}

// ownDispatch is a Dispatch of the row's own, built by roleRouteDispatchMux with configure and
// calling the listener at envoyURL, over a database of its own with an issue titled title on it,
// whose key it answers. A database's delivery intents are relayed by the one outbox that holds its
// publisher hold, so a second Dispatch over the rig's database would see what it commits sent by
// the rig's relay, with the rig's Dispatch's settings (dispatch://INFRA-7343); on a database of its
// own, its own relay sends them.
func (rig *roleRouteRig) ownDispatch(t *testing.T, envoyURL, title string, configure func(*dispatchapi.DepsInput)) (*dispatchRig, string) {
	t.Helper()
	own := &dispatchRig{database: migratedDispatchDatabase(t)}
	own.dispatch = roleRouteDispatchMux(t, own.database, envoyURL, rig.warm.client, configure)
	return own, own.issueKey(t, title)
}

// roleMessage has the person send body to role through the rig's Dispatch, as a message on issue
// key, and returns it, with its one attempt as the relay's first try of it left it (awaitTry,
// tried): settled, or, for an attempt the relay sends again later - one the listener refused
// because no session holds the role, one whose send Dispatch could not make yet - pending. The
// create sends nothing itself (dispatch://INFRA-7343): it answers the attempt pending.
func (rig *dispatchRig) roleMessage(t *testing.T, key, role, body string) rigMessage {
	t.Helper()
	created := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(created, roleMessageRequest(t, key, role, body))
	message := roleMessageCreated(t, role, created)
	rig.readRoleMessage(t, &message, "the relay's first try of the message to role:"+role, tried)
	return message
}

// readRoleMessage reads message's attempt from the rig's store until done holds of it (awaitTry)
// and puts it in message as it then stands.
func (rig *dispatchRig) readRoleMessage(t *testing.T, message *rigMessage, what string, done func(relayTry) bool) {
	t.Helper()
	try := rig.awaitTry(t, what, done, message.ID, message.target)
	delivery := &message.Deliveries[0]
	delivery.SessionID, delivery.State, delivery.Error = "", try.attempt.State, try.attempt.Error
	if try.attempt.SessionID != nil {
		delivery.SessionID = *try.attempt.SessionID
	}
}

// roleMessageRequest is the person's send of body to role, as a message on issue key.
func roleMessageRequest(t *testing.T, key, role, body string) *http.Request {
	t.Helper()
	return dispatchRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/messages",
		map[string]any{"body": body, "target": "role:" + role, "delivery": rigDeliveryMode}, rigUserHeader, rigHuman)
}

// roleMessageCreated is the message to role Dispatch's create answered in created, with its one
// attempt.
func roleMessageCreated(t *testing.T, role string, created *httptest.ResponseRecorder) rigMessage {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("the message to role:%s: status=%d body=%s", role, created.Code, created.Body.String())
	}
	message := decodeRigBody[rigMessage](t, created)
	if len(message.Deliveries) != 1 {
		t.Fatalf("the message to role:%s has attempts %+v, want one", role, message.Deliveries)
	}
	message.target = "role:" + role
	return message
}

// roleMention has the person post body on issue key mentioning role, and returns the comment and
// its mention's first attempt once that attempt has settled.
func (rig *roleRouteRig) roleMention(t *testing.T, key, role, body string) (string, rigDelivery) {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "role:" + role}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("the comment mentioning role:%s: status=%d body=%s", role, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	settled := testwait.Until(t, fmt.Sprintf("the first attempt of the mention of role:%s to settle", role), func() ([]rigDelivery, bool) {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/comments/"+comment.ID, nil)
		stored := decodeRigBody[struct {
			Comment rigComment `json:"comment"`
		}](t, read).Comment
		return stored.Deliveries, len(stored.Deliveries) == 1 && stored.Deliveries[0].State != "pending"
	})
	return comment.ID, settled[0]
}

// claimRoleAs has sessionID claim role outright through the warm listener's claim route, as a
// session's plugin does, and answers what went wrong, "" when the claim landed. It returns rather
// than failing the test, since a row also runs it from the listener's own goroutine.
func (rig *roleRouteRig) claimRoleAs(sessionID, role string) string {
	if recorder := postRoleClaim(roleSetHandler(rig.warm, rigMachineID, rig.warm.delivery.logger), sessionID, role, "", false); recorder.Code != http.StatusOK {
		return fmt.Sprintf("%s claims %s: status %d %s", sessionID, role, recorder.Code, recorder.Body.String())
	}
	return ""
}

func (rig *roleRouteRig) claim(t *testing.T, sessionID, role string) {
	t.Helper()
	if failure := rig.claimRoleAs(sessionID, role); failure != "" {
		t.Fatal(failure)
	}
}

// crash stops a session as a process that died does: its relay subscription goes with its
// connection, and its registration ages past the live window of the rig's session clock, which
// both listeners judge it by, with nothing else of it changed, so the listener still holds its
// consumer and the role's claim still names it.
func (rig *roleRouteRig) crash(t *testing.T, s *rigSession) {
	t.Helper()
	s.standIn.close()
	sessions, err := rig.warm.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	stored, err := sessions.Get(s.id)
	if err != nil {
		t.Fatalf("read %s's registration: %v", s.id, err)
	}
	var entry session.SessionEntry
	if err := json.Unmarshal(stored.Value(), &entry); err != nil {
		t.Fatalf("decode %s's registration: %v", s.id, err)
	}
	entry.UpdatedAt = rig.sessionClock.Now().Add(-(session.LiveWindow + time.Minute)).UnixMilli()
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode %s's registration: %v", s.id, err)
	}
	if _, err := sessions.Put(s.id, value); err != nil {
		t.Fatalf("age %s's registration: %v", s.id, err)
	}
}

// heard waits through the shared wait until a copy of each of texts has reached s, then reads
// what else reached s by a later action rather than a window: the frames that reach s before a
// marker stored on s's agent subject (relayedBeforeMarker). s's consumer follows its agent subject
// alone (register has it follow no topic), so every copy the stream held for s when the marker
// was stored reaches s before the marker. It answers the frames read that carry each of texts and
// of watched, by the text each carries; a frame that carries none of them is passed over.
func (rig *roleRouteRig) heard(t *testing.T, s *rigSession, texts []string, watched ...string) map[string][]relayedFrame {
	t.Helper()
	all := slices.Concat(texts, watched)
	frames := map[string][]relayedFrame{}
	take := func(frame relayedFrame) {
		for _, text := range all {
			if strings.Contains(string(frame.msg.Data), text) {
				frames[text] = append(frames[text], frame)
			}
		}
	}
	for {
		var missing []string
		for _, text := range texts {
			if len(frames[text]) == 0 {
				missing = append(missing, text)
			}
		}
		if len(missing) == 0 {
			break
		}
		take(testwait.Receive(t, fmt.Sprintf("a copy of each of %q at %s", missing, s.id), s.standIn.frames))
	}
	for _, frame := range rig.relayedBeforeMarker(t, s, "role-route-marker-") {
		take(frame)
	}
	return frames
}

// receivedOnce reports, with Errorf so the row's replies still run, each of texts that did not
// reach s exactly once, and each copy that does not carry role as its mark when role is set.
func receivedOnce(t *testing.T, s *rigSession, role string, frames map[string][]relayedFrame, texts ...string) {
	t.Helper()
	for _, text := range texts {
		got := frames[text]
		if len(got) != 1 {
			t.Errorf("%s received %d copies of %q, want it once", s.id, len(got), text)
			continue
		}
		if role != "" && got[0].item.Role != role {
			t.Errorf("%s received %q marked with role %q, want %q", s.id, text, got[0].item.Role, role)
		}
	}
}

// reply posts sessionID's reply callback, a body or an error, on attempt 1 of a message or a
// comment ("messages" or "comments", id), through Dispatch.
func (rig *roleRouteRig) reply(t *testing.T, kind, id, sessionID string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": sessionID}
	reply["attempt"] = 1
	return rig.asSession(t, http.MethodPost, "/api/v1/"+kind+"/"+id+"/reply", reply)
}

// listenerSend is one POST /v1/messages/send made straight to the listener Dispatch calls, as a
// Dispatch send with role set, presenting authorize; connectedOnly asks for a running session.
func listenerSend(handler http.Handler, target, role, key, authorize string, connectedOnly bool) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":"from %s","payload":"{}","idempotency_key":%q,"role":%q,"connected_only":%t}`, target, key, key, role, connectedOnly)
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	if authorize != "" {
		request.Header.Set("Authorization", authorize)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// refusedForRole fails the test unless response is the 403 naming the field role.
func refusedForRole(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	requireRefusalNaming(t, what, response.Code, response.Body.String(), http.StatusForbidden, "role")
}

// Dispatch sends a mention and a message for a route to role R whose holder is past the live
// window; each goes to the holder's own session, marked with R. The rows are c-dispatch-role-route's
// (1), (2), (5) and (6) and more, (7) to (10); (3) and (4) are the reply routes' alone, in
// internal/dispatch/api. Dispatch on its Google identity is
// TestADispatchSendForARoleOnItsGoogleIdentityIsTriedAgainUntilTheMetadataServerAnswers.
func TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole(t *testing.T) {
	t.Parallel()
	// The rows sharing this rig run one after another: its sendWatch runs the step a row sets
	// on whichever send reaches the listener next, and row (8) gives the cold listener a wake
	// reporter of its own while it runs. Row (2) has its own rig to isolate its relay clock.
	rig := newRoleRouteRig(t)
	key := rig.issueKey(t, "Role-route sends")

	t.Run("(1) a different session takes R: it receives each once, and its reply and its error callback are accepted", func(t *testing.T) {
		const role = "route-takeover"
		holder := rig.register(t, "ses_route_takeover_a", "Holder A")
		rig.claim(t, holder.id, role)
		rig.crash(t, holder)
		message := rig.roleMessage(t, key, role, "Takeover message one")
		failing := rig.roleMessage(t, key, role, "Takeover message two")
		comment, attempt := rig.roleMention(t, key, role, "Takeover mention one")
		failingComment, _ := rig.roleMention(t, key, role, "Takeover mention two")
		for _, delivery := range append(message.Deliveries, failing.Deliveries...) {
			if delivery.SessionID != holder.id || delivery.Error != nil {
				t.Fatalf("a message to role:%s went %+v, want to %s", role, delivery, holder.id)
			}
		}
		if attempt.SessionID == nil || *attempt.SessionID != holder.id || attempt.Error != nil {
			t.Fatalf("the mention of role:%s went %+v, want to %s", role, attempt, holder.id)
		}

		next := rig.register(t, "ses_route_takeover_b", "Holder B")
		rig.claim(t, next.id, role)
		texts := []string{"Takeover message one", "Takeover message two", "Takeover mention one", "Takeover mention two"}
		receivedOnce(t, next, role, rig.heard(t, next, texts), texts...)

		if answered := rig.reply(t, "messages", message.ID, next.id, map[string]any{"body": "B answers message one."}); answered.Code != http.StatusCreated {
			t.Errorf("B's reply to the message: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if failed := rig.reply(t, "messages", failing.ID, next.id, map[string]any{"error": "B cannot run message two"}); failed.Code != http.StatusOK {
			t.Errorf("B's error callback on the message: status=%d body=%s, want 200", failed.Code, failed.Body.String())
		}
		if answered := rig.reply(t, "comments", comment, next.id, map[string]any{"body": "B answers mention one."}); answered.Code != http.StatusCreated {
			t.Errorf("B's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if failed := rig.reply(t, "comments", failingComment, next.id, map[string]any{"error": "B cannot run mention two"}); failed.Code != http.StatusOK {
			t.Errorf("B's error callback on the mention: status=%d body=%s, want 200", failed.Code, failed.Body.String())
		}
	})

	t.Run("(2) no takeover, the holder continues: it receives each once, and its reply is accepted", func(t *testing.T) {
		// A rig of this row's own keeps other rows' unanswered frames from satisfying its
		// receipt-deadline witness and leaves their relay retries on the real clock.
		relayClock := clocktest.New(time.Now())
		rig := newRoleRouteRig(t, func(relays *sessionRelays) {
			relays.clock = relayClock
		})
		key := rig.issueKey(t, "Role-route sends to the returning holder")
		const role = "route-continues"
		holder := rig.register(t, "ses_route_continues", "Holder")
		rig.claim(t, holder.id, role)
		rig.crash(t, holder)
		message := rig.roleMessage(t, key, role, "Continues message")
		comment, _ := rig.roleMention(t, key, role, "Continues mention")

		// End the unanswered frame's receipt wait, then hold the relay's pause timer. Opening
		// the replacement subscription cannot let the old epoch send again: only the new
		// epoch's registration can end this pause, by cancelling the old run (sessionRelays.apply).
		expireReceiptWait(t, relayClock)
		testwait.Until(t, "the offline relay to pause on the held clock", func() (int, bool) {
			pauses := len(edgeSessionLogLines(rig.deliveryLog.String(), "INFO", relayPausedPrefix, holder.id))
			return pauses, pauses > 0
		})
		relayClock.AwaitArmedAt(t, "the held relay pause", relayClock.Now().Add(relayPauseFirst))
		awaitSessionConsumerStored(t, rig.warm.client.Conn, holder.id)

		resumed := rig.register(t, holder.id, "Holder")
		texts := []string{"Continues message", "Continues mention"}
		receivedOnce(t, resumed, "", rig.heard(t, resumed, texts), texts...)
		if answered := rig.reply(t, "messages", message.ID, holder.id, map[string]any{"body": "Back, and answering."}); answered.Code != http.StatusCreated {
			t.Errorf("the holder's reply to the message: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if answered := rig.reply(t, "comments", comment, holder.id, map[string]any{"body": "Back, and answering the mention."}); answered.Code != http.StatusCreated {
			t.Errorf("the holder's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
	})

	t.Run("(5) only Dispatch's own principal may mark a send with a role, and its refreshed token is taken", func(t *testing.T) {
		const role = "route-principal"
		holder := rig.register(t, "ses_route_principal", "Holder")
		rig.claim(t, holder.id, role)

		const session = "ses_route_principal_caller"
		rig.broker.Says("session-broker-token", sessionAnswer(session, "ada@example.com", rig.caller.JKT()))
		dpop := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/send", "session-broker-token",
			fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":"from a session","payload":"{}","idempotency_key":"principal-broker","role":%q}`, holder.id, role))
		fromSession := httptest.NewRecorder()
		rig.listener.ServeHTTP(fromSession, dpop)
		refusedForRole(t, "a send with role from a session's broker token", fromSession)
		refusedForRole(t, "a send with role on the shared token", listenerSend(rig.listener, holder.id, role, "principal-shared", "Bearer "+rigSharedToken, false))
		refusedForRole(t, "a send with role from another service's principal",
			listenerSend(rig.listener, holder.id, role, "principal-other", "Bearer "+rig.issuer.token(t, listenerListedSubject), false))
		open := apiAuth(listenerAPIAuth{logger: listenerRigLogger(t, "open listener")}, v1Routes(t, rig.cold))
		refusedForRole(t, "a send with role and no credential to an open listener", listenerSend(open, holder.id, role, "principal-none", "", false))
		unconfigured := *rig.cold
		useDispatchPrincipal(&unconfigured, "")
		refusedForRole(t, "a send with role from Dispatch's principal to a listener that names no Dispatch principal",
			listenerSend(apiAuth(listenerAPIAuth{verifier: rig.issuer.verifier, logger: listenerRigLogger(t, "unconfigured listener auth")}, v1Routes(t, &unconfigured)),
				holder.id, role, "principal-unconfigured", "Bearer "+rig.issuer.token(t, rigDispatchPrincipal), false))
		if accepted := listenerSend(rig.listener, holder.id, role, "principal-dispatch", "Bearer "+rig.issuer.token(t, rigDispatchPrincipal), false); accepted.Code != http.StatusOK {
			t.Fatalf("a send with role from Dispatch's principal: status %d body %s, want 200", accepted.Code, accepted.Body.String())
		}

		// Dispatch's own client and token source, calling a listener of the row's own whose
		// verifier judges a token's exp on a clock the row moves (oidc.NewWithKeysOn). The first
		// send presents the token the file holds. The file is then rewritten with a new token, as
		// the kubelet rewrites a projected token before it expires, and the verifier's clock is
		// moved past the first token's exp, so the listener refuses that token (checked). The next
		// send is made only on the rotated token: a Dispatch that kept the token it read first
		// would present the refused one on both of its tries, and a send for a role is made on no
		// other credential (dispatchenvoy.Client.do). The rig's listener keeps the wall clock, so
		// the tokens the other rows present stay live.
		verifierClock := clocktest.New(time.Now())
		keys, err := oidc.NewKeys(testwait.Context(t), rig.issuer.issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
		if err != nil {
			t.Fatalf("read the issuer's discovery document: %v", err)
		}
		expiring := apiAuth(listenerAPIAuth{
			token:    rigSharedToken,
			verifier: oidc.DiscoveredVerifier(oidc.NewWithKeysOn(rig.issuer.issuer.URL(), listenerTestAudience, keys, verifierClock), oidc.WithWaitArm(testwait.BoundArm(t))),
			accounts: []string{rigDispatchPrincipal},
			logger:   listenerRigLogger(t, "listener auth on the row's clock"),
		}, v1Routes(t, rig.cold))
		server := httptest.NewServer(expiring)
		t.Cleanup(server.Close)
		claims := rig.issuer.issuer.Claims(rigDispatchPrincipal, listenerTestAudience)
		expiry := time.Unix(claims["exp"].(int64), 0)
		firstToken := rig.issuer.issuer.Mint(t, rig.issuer.key, claims)
		tokenFile := accountTokenFile(t, firstToken)
		refreshing, refreshingKey := rig.ownDispatch(t, server.URL, "Role-route sends on a refreshed token", func(input *dispatchapi.DepsInput) {
			presentAccountToken(input, tokenFile)
		})
		first := refreshing.roleMessage(t, refreshingKey, role, "Principal message before the rotation")
		if got := first.Deliveries[0]; got.State != "sent" || got.SessionID != holder.id || got.Error != nil {
			t.Fatalf("the send on the first token = %+v, want sent to %s", got, holder.id)
		}
		rotated := rig.issuer.issuer.Claims(rigDispatchPrincipal, listenerTestAudience)
		rotated["exp"] = expiry.Add(time.Hour).Unix()
		rotateAccountToken(t, tokenFile, rig.issuer.issuer.Mint(t, rig.issuer.key, rotated))
		verifierClock.Set(expiry.Add(time.Second))
		if expired := listenerSend(expiring, holder.id, role, "principal-expired", "Bearer "+firstToken, false); expired.Code != http.StatusUnauthorized {
			t.Fatalf("premise: the first token, once the listener's clock passed its exp: status %d body %s, want 401", expired.Code, expired.Body.String())
		}
		second := refreshing.roleMessage(t, refreshingKey, role, "Principal message after the rotation")
		if got := second.Deliveries[0]; got.State != "sent" || got.SessionID != holder.id || got.Error != nil {
			t.Fatalf("the send after the first token expired = %+v, want sent to %s on the rotated token", got, holder.id)
		}
		texts := []string{"Principal message before the rotation", "Principal message after the rotation"}
		receivedOnce(t, holder, role, rig.heard(t, holder, texts), texts...)
	})

	t.Run("(6) Dispatch resolved holder A and B takes R before the send arrives: it is kept for R, answered 202 kept, and B receives it once", func(t *testing.T) {
		const role = "route-moved"
		holder := rig.register(t, "ses_route_moved_a", "Holder A")
		rig.claim(t, holder.id, role)
		next := rig.register(t, "ses_route_moved_b", "Holder B")
		claimed := make(chan string, 1)
		rig.sends.beforeNextSend(func() { claimed <- rig.claimRoleAs(next.id, role) })
		before := len(rig.sends.answered())

		message := rig.roleMessage(t, key, role, "Moved message")
		if failure := testwait.Receive(t, "B's claim of "+role+", made after Dispatch resolved A and before the send reached the listener", claimed); failure != "" {
			t.Fatal(failure)
		}
		answers := rig.sends.answered()[before:]
		var answer struct {
			Recipient string `json:"recipient"`
			Kept      bool   `json:"kept"`
			KeptUntil int64  `json:"kept_until"`
		}
		if len(answers) != 1 || json.Unmarshal([]byte(answers[0].body), &answer) != nil ||
			answers[0].status != http.StatusAccepted || !answer.Kept || answer.KeptUntil == 0 || answer.Recipient != holder.id {
			t.Errorf("the listener answered the send %+v, want one 202 kept for role %s naming %s and kept_until", answers, role, holder.id)
		}
		if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.id || got.Error != nil {
			t.Errorf("the attempt = %+v, want sent, naming %s, the holder Dispatch resolved", got, holder.id)
		}
		receivedOnce(t, next, role, rig.heard(t, next, []string{"Moved message"}), "Moved message")
		// A's stand-in takes what the stream holds on A's agent subject alone, and the listener
		// kept the send on the role's kept lane, whose handover forwards it to the role's holder,
		// B. So once B's copy has arrived, A's subject holds no copy, and a marker stored there
		// reaches A with no copy before it.
		if stored := rig.storedWith(t, contracts.LegacyAgentSubject(holder.id), "Moved message"); stored != 0 {
			t.Errorf("A's agent subject holds %d copies of the message kept for %s, want none", stored, role)
		}
		if got := rig.heard(t, holder, nil, "Moved message")["Moved message"]; len(got) != 0 {
			t.Errorf("A, which no longer holds %s, received the message %d times, want none", role, len(got))
		}
	})

	t.Run("(7) Dispatch with no identity refuses a send for R, naming the setting, and sends nothing unmarked; with its identity the same send is made", func(t *testing.T) {
		const role = "route-no-identity"
		holder := rig.register(t, "ses_route_no_identity", "Holder")
		rig.claim(t, holder.id, role)
		shared, sharedKey := rig.ownDispatch(t, rig.url, "Role-route sends with no identity", func(input *dispatchapi.DepsInput) {
			input.EnvoyToken = rigSharedToken
		})
		before := len(rig.sends.answered())
		refused := shared.roleMessage(t, sharedKey, role, "No-identity message")
		got := refused.Deliveries[0]
		if got.State != "failed" || got.Error == nil || !strings.Contains(*got.Error, "ENVOY_ACCOUNT_TOKEN_FILE") ||
			!strings.Contains(*got.Error, "Dispatch's identity at the Envoy listener") {
			t.Fatalf("the send for %s from a Dispatch with no identity = %+v, want failed, its reason naming ENVOY_ACCOUNT_TOKEN_FILE and the README section", role, got)
		}
		// Dispatch refuses a send for a role it presents no identity for before it calls the
		// listener (dispatchenvoy.ErrNoListenerIdentity), and every send that reaches the listener
		// passes the rig's sendWatch: none reached it.
		if sent := rig.sends.answered()[before:]; len(sent) != 0 {
			t.Fatalf("a Dispatch with no identity made %d sends to the listener for the send for %s it refused (%+v), want none", len(sent), role, sent)
		}
		sent := rig.roleMessage(t, key, role, "Identity message")
		if got := sent.Deliveries[0]; got.State != "sent" || got.SessionID != holder.id || got.Error != nil {
			t.Fatalf("control: the send for %s from a Dispatch with its identity = %+v, want sent to %s", role, got, holder.id)
		}
		// The send with Dispatch's identity is the later action: its copy, and the marker after
		// it, reach the holder after any copy of the refused send.
		frames := rig.heard(t, holder, []string{"Identity message"}, "No-identity message")
		if unmarked := frames["No-identity message"]; len(unmarked) != 0 {
			t.Fatalf("the holder received %d copies of a send Dispatch refused, the first marked %q; want none", len(unmarked), roleOf(unmarked))
		}
		receivedOnce(t, holder, role, frames, "Identity message")
	})

	// sendAfterRelease has the role's claim deleted, as the reaper deletes a released pod's,
	// between Dispatch's lookup of role and its send of body, and has the person send body to role.
	// It returns the message as its create answered, and the listener's answers to its send.
	sendAfterRelease := func(t *testing.T, role, body string) (rigMessage, []watchedSend) {
		t.Helper()
		claims, err := rig.warm.client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role bucket: %v", err)
		}
		released := make(chan error, 1)
		rig.sends.beforeNextSend(func() { released <- claims.Delete(role) })
		before := len(rig.sends.answered())
		message := rig.roleMessage(t, key, role, body)
		if err := testwait.Receive(t, "the delete of "+role+"'s claim, made after Dispatch's lookup and before the send reached the listener", released); err != nil {
			t.Fatalf("delete role %s's claim: %v", role, err)
		}
		// The first answer after before is the relay's first try's, the one the delete went
		// before: a later one is a try the relay's back-off brought round since.
		return message, rig.sends.answered()[before : before+1]
	}
	// releasedBeforeSend is sendAfterRelease, and it fails the test unless the listener refused the
	// send 404 with code role_not_kept and kept nothing, and Dispatch kept the attempt pending.
	releasedBeforeSend := func(t *testing.T, role, body string) rigMessage {
		t.Helper()
		message, answers := sendAfterRelease(t, role, body)
		requireNotKept(t, answers, role)
		if got := len(storedEnvelopes(t, rig.warm.client, bus.KeptRoleSubject(role))); got != 0 {
			t.Fatalf("role %s's kept lane holds %d copies after the refused send; want none", role, got)
		}
		if got := message.Deliveries[0]; got.State != "pending" || got.Error != nil {
			t.Fatalf("the attempt = %+v, want pending with no error: Dispatch sends it again until a session holds %s", got, role)
		}
		return message
	}
	// settleForTest ends the message's attempt 1, which the relay keeps pending while no session
	// holds its role, so the relay's next try of it, on its back-off, sends nothing in a later row.
	settleForTest := func(t *testing.T, message rigMessage) {
		ended, err := rig.database.Pool.Exec(context.Background(), `
			update comment_deliveries set state = 'failed', error = 'ended by the test'
			where comment_id = $1 and target = $2 and attempt = 1 and state = 'pending'`, message.ID, message.target)
		if err != nil {
			t.Errorf("end message %s's pending attempt: %v", message.ID, err)
		} else if ended.RowsAffected() != 1 {
			t.Errorf("ended %d pending attempts of message %s, want its attempt 1", ended.RowsAffected(), message.ID)
		}
	}
	// resumeAfter moves the message's attempt back by age, as if it had opened that long ago, and
	// returns the listener's answers to the sends from then until the relay's next try of it after
	// the move, or, with untilSettled, until the relay settles it. The relay tries a backed-off
	// attempt again on its own back-off (retry.Delay) and judges the role's hour by the attempt's
	// age, where the delivery sweep's pass sent it again before the relay (dispatch://INFRA-7343).
	resumeAfter := func(t *testing.T, message rigMessage, age time.Duration, untilSettled bool) []watchedSend {
		t.Helper()
		moved, err := rig.database.Pool.Exec(t.Context(), `
			update comment_deliveries set created_at = now() - make_interval(secs => $3)
			where comment_id = $1 and target = $2 and attempt = 1`, message.ID, message.target, age.Seconds())
		if err != nil {
			t.Fatalf("move message %s's attempt back by %s: %v", message.ID, age, err)
		}
		if moved.RowsAffected() != 1 {
			t.Fatalf("moved %d attempts of message %s back by %s, want its attempt 1", moved.RowsAffected(), message.ID, age)
		}
		before := len(rig.sends.answered())
		left := rig.awaitTry(t, "message "+message.ID+"'s attempt as the move left it", func(relayTry) bool { return true }, message.ID, message.target)
		rig.awaitTry(t, "the relay's next try of message "+message.ID, func(try relayTry) bool {
			return settled(try) || (!untilSettled && try.tries > left.tries)
		}, message.ID, message.target)
		return rig.sends.answered()[before:]
	}
	// requireEachNotKept fails the test unless answers holds a send's answer and each is the
	// listener's refusal that kept nothing (requireNotKept): the relay may have tried the attempt
	// more than once in the window answers covers, on its own back-off.
	requireEachNotKept := func(t *testing.T, answers []watchedSend, role string) {
		t.Helper()
		if len(answers) == 0 {
			t.Fatalf("the listener answered no send for role %s, want each refused 404 role_not_kept", role)
		}
		for _, answer := range answers {
			requireNotKept(t, []watchedSend{answer}, role)
		}
	}
	// attemptOf is the message's attempt 1 as Dispatch's store holds it now.
	attemptOf := func(t *testing.T, message rigMessage) (state string, failure *string) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select state, error from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1`, message.ID, message.target,
		).Scan(&state, &failure); err != nil {
			t.Fatalf("read message %s's attempt: %v", message.ID, err)
		}
		return state, failure
	}

	t.Run("(8) Dispatch resolved holder A and R's claim is gone before the send arrives: the send is refused 404 with code role_not_kept and nothing kept, R's wake is reported, and the attempt stays pending", func(t *testing.T) {
		const role = "route-released"
		holder := rig.register(t, "ses_route_released_a", "Holder A")
		rig.claim(t, holder.id, role)
		wakesCtx, stopWakes := context.WithCancel(context.Background())
		t.Cleanup(stopWakes)
		rig.cold.wakes = newWakeReporter(wakesCtx, rig.cold.client)
		t.Cleanup(func() { rig.cold.wakes = nil })
		wakes, err := rig.cold.client.Conn.SubscribeSync(bus.LegionWakeTopic)
		if err != nil {
			t.Fatalf("subscribe to the wake reports: %v", err)
		}
		t.Cleanup(func() { _ = wakes.Unsubscribe() })

		message := releasedBeforeSend(t, role, "Released message")
		// The relay tries this pending attempt again on its back-off, which would send it in the
		// rows after this one; it is settled here so the sends of each of them are the attempt the
		// row is about.
		t.Cleanup(func() { settleForTest(t, message) })
		awaitWake(t, wakes, wakeKindRole, role)
	})

	t.Run("(8a) R's claim is gone before Dispatch's send arrives and B takes R inside the hour: B receives the message once and the attempt is sent", func(t *testing.T) {
		const role = "route-released-taken"
		holder := rig.register(t, "ses_route_released_taken_a", "Holder A")
		rig.claim(t, holder.id, role)
		// Check receipt across the holder gap without depending on the first send's status.
		message, _ := sendAfterRelease(t, role, "Taken message")
		next := rig.register(t, "ses_route_released_taken_b", "Holder B")
		rig.claim(t, next.id, role)
		resumeAfter(t, message, 2*time.Minute, true)
		receivedOnce(t, next, role, rig.heard(t, next, []string{"Taken message"}), "Taken message")
		if state, failure := attemptOf(t, message); state != "sent" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) once B holds %s, want sent", state, failure, role)
		}
	})

	t.Run("(8b) R's claim is gone before the send arrives and no session takes R: each try of the relay inside the hour sends again and keeps the attempt pending, and the first send past the hour settles it failed with the listener's reason", func(t *testing.T) {
		const role = "route-released-unclaimed"
		holder := rig.register(t, "ses_route_released_unclaimed_a", "Holder A")
		rig.claim(t, holder.id, role)
		message := releasedBeforeSend(t, role, "Unclaimed message")

		requireEachNotKept(t, resumeAfter(t, message, 2*time.Minute, false), role)
		if state, failure := attemptOf(t, message); state != "pending" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) after a try inside the hour, want pending", state, failure)
		}
		requireEachNotKept(t, resumeAfter(t, message, 61*time.Minute, true), role)
		state, failure := attemptOf(t, message)
		if state != "failed" || failure == nil || !strings.Contains(*failure, "nothing was kept, because the send names no source_session") {
			t.Fatalf("the attempt is %s (error %v) after a try past the hour, want failed naming why nothing was kept", state, failure)
		}
	})

	t.Run("(8c) an off-route comment mention survives a holder gap or fails at its bound", func(t *testing.T) {
		for _, recoverHolder := range []bool{true, false} {
			name := "the holder returns inside the hour"
			if !recoverHolder {
				name = "no holder returns inside the hour"
			}
			t.Run(name, func(t *testing.T) {
				role := fmt.Sprintf("route-gap-mention-%t", recoverHolder)
				body := "Off-route mention " + role
				holder := rig.register(t, "ses_"+role+"_a", "Holder A")
				rig.claim(t, holder.id, role)
				claims, err := rig.warm.client.JS().KeyValue(bus.RoleClaimBucket)
				if err != nil {
					t.Fatal(err)
				}
				released := make(chan error, 1)
				rig.sends.beforeNextSend(func() { released <- claims.Delete(role) })
				before := len(rig.sends.answered())
				response := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
					"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "role:" + role}},
				})
				if response.Code != http.StatusCreated {
					t.Fatalf("create comment: status %d, body %s", response.Code, response.Body.String())
				}
				comment := decodeRigBody[rigComment](t, response)
				testwait.Eventually(t, "the listener answers the comment's first send", func() bool {
					return len(rig.sends.answered()) > before
				})
				if err := testwait.Receive(t, "the delete of "+role+"'s claim, made before the mention's send reached the listener", released); err != nil {
					t.Fatalf("delete role claim before send: %v", err)
				}
				requireNotKept(t, rig.sends.answered()[before:before+1], role)
				// The relay backs the refused try off: the attempt stays pending under the claim
				// the relay keeps while its delivery intent is pending, so no older build's sender,
				// which takes only a claim-free attempt, sends it again, and it is tried again on the
				// relay's back-off (dispatch://INFRA-7343/spec#b-r-two-builds, "Two builds at once").
				backedOff := rig.awaitTry(t, "the relay to back the refused mention off", tried, comment.ID, "role:"+role)
				if got := backedOff.attempt; got.State != "pending" || got.Error != nil || backedOff.tries < 1 || !backedOff.claimed {
					t.Fatalf("after the refusal: %s; want the original attempt pending under the relay's claim, its try backed off", backedOff)
				}
				age := 61 * time.Minute
				if recoverHolder {
					age = 2 * time.Minute
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update comment_deliveries set created_at = now() - make_interval(secs => $3)
					where comment_id = $1 and target = $2 and attempt = 1`, comment.ID, "role:"+role, age.Seconds()); err != nil {
					t.Fatalf("set the mention attempt's age: %v", err)
				}
				if recoverHolder {
					next := rig.register(t, "ses_"+role+"_b", "Holder B")
					rig.claim(t, next.id, role)
					receivedOnce(t, next, role, rig.heard(t, next, []string{body}), body)
					sent := rig.awaitTry(t, "the relay to settle the mention once B holds "+role, settled, comment.ID, "role:"+role)
					if got := sent.attempt; got.State != "sent" || got.Error != nil {
						t.Fatalf("after B claims the role: %s; want sent", sent)
					}
					return
				}
				failed := rig.awaitTry(t, "the relay to settle the mention past the hour", settled, comment.ID, "role:"+role)
				if got := failed.attempt; got.State != "failed" || got.Error == nil || !strings.Contains(*got.Error, "nothing was kept, because the send names no source_session") {
					t.Fatalf("after the hour: %s; want failed with the listener's reason", failed)
				}
			})
		}
	})

	t.Run("(9) a send for R that asks connected_only, whose claim names another session, is refused 409 and keeps nothing", func(t *testing.T) {
		const role = "route-connected-only"
		holder := rig.register(t, "ses_route_connected_only_a", "Holder A")
		rig.claim(t, holder.id, role)
		next := rig.register(t, "ses_route_connected_only_b", "Holder B")
		rig.claim(t, next.id, role)
		kept := func() int {
			t.Helper()
			return len(storedEnvelopes(t, rig.warm.client, bus.KeptRoleSubject(role)))
		}
		send := func(key string, connectedOnly bool) *httptest.ResponseRecorder {
			return listenerSend(rig.listener, holder.id, role, key, "Bearer "+rig.issuer.token(t, rigDispatchPrincipal), connectedOnly)
		}

		refused := send("connected-only-moved", true)
		if refused.Code != http.StatusConflict {
			t.Fatalf("a connected_only send to %s for %s, whose claim names %s: status %d body %s, want 409", holder.id, role, next.id, refused.Code, refused.Body.String())
		}
		if got := kept(); got != 0 {
			t.Fatalf("role %s's kept lane holds %d copies after the refused connected_only send; want none", role, got)
		}
		if accepted := send("connected-only-control", false); accepted.Code != http.StatusAccepted {
			t.Fatalf("control: the same send without connected_only: status %d body %s, want 202 kept", accepted.Code, accepted.Body.String())
		}
		if got := kept(); got != 1 {
			t.Fatalf("control: role %s's kept lane holds %d copies after the send without connected_only; want 1", role, got)
		}
	})

	t.Run("(10) Dispatch's token file holds no token when a send for R starts and a live one moments later: the attempt is tried again and sent, marked", func(t *testing.T) {
		const role, text = "route-token-late", "Message sent once the token is there"
		holder := rig.register(t, "ses_route_token_late", "Holder")
		rig.claim(t, holder.id, role)
		path := filepath.Join(t.TempDir(), "dispatch-account-token")
		late, lateKey := rig.ownDispatch(t, rig.url, "Role-route sends before the token is there", func(input *dispatchapi.DepsInput) {
			presentAccountToken(input, path)
		})
		// The relay's first try finds the file empty and backs the attempt off (an account token
		// Dispatch could not present is tried again); the kubelet's first write of the projected
		// token comes then, the file written whole and renamed into place, and the relay's next
		// try, on its back-off (dispatch://INFRA-7343), presents it.
		message := late.roleMessage(t, lateKey, role, text)
		if got := message.Deliveries[0]; got.State != "pending" || got.Error != nil {
			t.Fatalf("premise: the first try with no token in the file left the attempt %+v, want pending, backed off", got)
		}
		rotateAccountToken(t, path, rig.issuer.token(t, rigDispatchPrincipal))
		late.readRoleMessage(t, &message, "the relay to settle the message once the token file holds a token", settled)
		if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.id || got.Error != nil {
			t.Fatalf("the attempt begun before the token file held a token = %+v, want sent to %s once the file held one", got, holder.id)
		}
		frames := rig.heard(t, holder, []string{text})[text]
		if len(frames) != 1 || frames[0].item.Role != role {
			t.Fatalf("the holder received %d copies, the first marked %q; want one copy marked %s", len(frames), roleOf(frames), role)
		}
	})
}

// Dispatch on its Google identity (ENVOY_ACCOUNT_GOOGLE_AUDIENCE) whose metadata server does not
// answer for a moment, as one that restarts does: the attempt of a send for a role is tried again
// and sent, marked.
func TestADispatchSendForARoleOnItsGoogleIdentityIsTriedAgainUntilTheMetadataServerAnswers(t *testing.T) {
	// Not parallel: t.Setenv sets GCE_METADATA_HOST for the whole process, since googleidentity
	// reads the metadata server's host from the process's environment alone, and t.Setenv refuses
	// a test that runs in parallel.
	rig := newRoleRouteRig(t)
	const role, text = "route-metadata-outage", "Message sent once the metadata server answers"
	holder := rig.register(t, "ses_route_metadata_outage", "Holder")
	rig.claim(t, holder.id, role)
	// The metadata server drops its first four connections, as one that restarts does, and then
	// mints the identity token the rig's listener verifies as Dispatch's principal.
	token := rig.issuer.token(t, rigDispatchPrincipal)
	var asked atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) <= 4 {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			_, _ = w.Write([]byte(token))
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			_, _ = w.Write([]byte("dispatch@example-project.iam.gserviceaccount.com"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer metadata.Close()
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
	google, key := rig.ownDispatch(t, rig.url, "Role-route sends on Google identity", func(input *dispatchapi.DepsInput) {
		input.EnvoyAccountTokenFile = ""
		input.EnvoyGoogleAudience = "envoy-listener"
	})
	// The relay backs the attempt off on each try the metadata server drops and tries it again on
	// its back-off (dispatch://INFRA-7343) until one presents the token.
	message := google.roleMessage(t, key, role, text)
	google.readRoleMessage(t, &message, "the relay to settle the message once the metadata server answers", settled)
	if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.id || got.Error != nil {
		t.Fatalf("the attempt begun while the metadata server did not answer = %+v, want sent to %s once it answered", got, holder.id)
	}
	if n := asked.Load(); n <= 4 {
		t.Fatalf("the metadata server was asked %d times, want more than the 4 it dropped", n)
	}
	frames := rig.heard(t, holder, []string{text})[text]
	if len(frames) != 1 || frames[0].item.Role != role {
		t.Fatalf("the holder received %d copies, the first marked %q; want one copy marked %s", len(frames), roleOf(frames), role)
	}
}

// roleOf is the role mark of the first of frames, "" when there is none.
func roleOf(frames []relayedFrame) string {
	if len(frames) == 0 {
		return ""
	}
	return frames[0].item.Role
}

// v1Routes is d's /v1 mux, with no API auth in front of it.
func v1Routes(t *testing.T, d *listenerDeps) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	registerV1Routes(mux, d, rigMachineID, listenerRigLogger(t, "listener routes"))
	return mux
}
