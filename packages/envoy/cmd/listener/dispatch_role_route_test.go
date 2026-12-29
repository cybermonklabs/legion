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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	rigDispatchPrincipal = "system:serviceaccount:dispatch:example-dispatch"
	rigSharedToken       = "listener-shared-token"
)

type roleRouteRig struct {
	*dispatchRig
	issuer   clusterIssuer
	listener http.Handler
	url      string
	sends    *sendWatch
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
	nats     string
}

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

func (s *sendWatch) beforeNextSend(step func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = step
}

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

func accountTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-account-token")
	rotateAccountToken(t, path, token)
	return path
}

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

type rigMessage struct {
	ID         string `json:"id"`
	Deliveries []struct {
		SessionID string  `json:"session_id"`
		State     string  `json:"state"`
		Error     *string `json:"error"`
	} `json:"deliveries"`
}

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

func requireEachNotKept(t *testing.T, answers []watchedSend, role string) {
	t.Helper()
	if len(answers) == 0 {
		t.Fatalf("the listener answered no send for role %s, want each refused 404 role_not_kept", role)
	}
	for _, answer := range answers {
		requireNotKept(t, []watchedSend{answer}, role)
	}
}

func (rig *roleRouteRig) ownDispatch(t *testing.T, envoyURL, title string, configure func(*dispatchapi.DepsInput)) (*dispatchRig, string) {
	t.Helper()
	own := &dispatchRig{database: migratedDispatchDatabase(t)}
	own.dispatch = roleRouteDispatchMux(t, own.database, envoyURL, rig.warm.client, configure)
	return own, own.issueKey(t, title)
}

func (rig *dispatchRig) roleMessage(t *testing.T, key, role, body string) rigMessage {
	t.Helper()
	created := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(created, roleMessageRequest(t, key, role, body))
	message := roleMessageCreated(t, role, created)
	rig.readRoleMessage(t, &message, "the relay's first try of the message to role:"+role, tried)
	return message
}

func (rig *dispatchRig) readRoleMessage(t *testing.T, message *rigMessage, what string, done func(relayTry) bool) {
	t.Helper()
	try := rig.awaitTry(t, what, messageTry, done, message.ID)
	delivery := &message.Deliveries[0]
	delivery.SessionID, delivery.State, delivery.Error = "", try.attempt.State, try.attempt.Error
	if try.attempt.SessionID != nil {
		delivery.SessionID = *try.attempt.SessionID
	}
}

func roleMessageRequest(t *testing.T, key, role, body string) *http.Request {
	t.Helper()
	return dispatchRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/messages",
		map[string]any{"body": body, "target": "role:" + role, "delivery": rigDeliveryMode}, rigUserHeader, rigHuman)
}

func roleMessageCreated(t *testing.T, role string, created *httptest.ResponseRecorder) rigMessage {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("the message to role:%s: status=%d body=%s", role, created.Code, created.Body.String())
	}
	message := decodeRigBody[rigMessage](t, created)
	if len(message.Deliveries) != 1 {
		t.Fatalf("the message to role:%s has attempts %+v, want one", role, message.Deliveries)
	}
	return message
}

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

func (rig *roleRouteRig) reply(t *testing.T, kind, id, sessionID string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": sessionID}
	reply["attempt"] = 1
	return rig.asSession(t, http.MethodPost, "/api/v1/"+kind+"/"+id+"/reply", reply)
}

func (rig *roleRouteRig) sendAfterRelease(t *testing.T, key, role, body string) (rigMessage, []watchedSend) {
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
	return message, rig.sends.answered()[before : before+1]
}

func (rig *roleRouteRig) releasedBeforeSend(t *testing.T, key, role, body string) rigMessage {
	t.Helper()
	message, answers := rig.sendAfterRelease(t, key, role, body)
	requireNotKept(t, answers, role)
	if got := len(storedEnvelopes(t, rig.warm.client, bus.KeptRoleSubject(role))); got != 0 {
		t.Fatalf("role %s's kept lane holds %d copies after the refused send; want none", role, got)
	}
	if got := message.Deliveries[0]; got.State != "pending" || got.Error != nil {
		t.Fatalf("the attempt = %+v, want pending with no error: Dispatch sends it again until a session holds %s", got, role)
	}
	return message
}

func (rig *roleRouteRig) settleForTest(t *testing.T, message rigMessage) {
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update message_deliveries set state = 'failed', error = 'ended by the test'
		where message_id = $1 and attempt = 1 and state = 'pending'`, message.ID); err != nil {
		t.Errorf("end message %s's pending attempt: %v", message.ID, err)
	}
}

func (rig *roleRouteRig) resumeAfter(t *testing.T, message rigMessage, age time.Duration, untilSettled bool) []watchedSend {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update message_deliveries set created_at = now() - make_interval(secs => $2)
		where message_id = $1 and attempt = 1`, message.ID, age.Seconds()); err != nil {
		t.Fatalf("move message %s's attempt back by %s: %v", message.ID, age, err)
	}
	before := len(rig.sends.answered())
	moved := rig.awaitTry(t, "message "+message.ID+"'s attempt as the move left it", messageTry, func(relayTry) bool { return true }, message.ID)
	rig.awaitTry(t, "the relay's next try of message "+message.ID, messageTry, func(try relayTry) bool {
		return settled(try) || (!untilSettled && try.tries > moved.tries)
	}, message.ID)
	return rig.sends.answered()[before:]
}

func (rig *roleRouteRig) attemptOf(t *testing.T, message rigMessage) (state string, failure *string) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select state, error from message_deliveries where message_id = $1 and attempt = 1`, message.ID,
	).Scan(&state, &failure); err != nil {
		t.Fatalf("read message %s's attempt: %v", message.ID, err)
	}
	return state, failure
}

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

func refusedForRole(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	requireRefusalNaming(t, what, response.Code, response.Body.String(), http.StatusForbidden, "role")
}

func TestARoleOfAnotherProjectGetsTheMessage(t *testing.T) {
	t.Parallel()
	dispatchstoretest.SkipWithoutDatabase(t)
	rig := newRoleRouteRig(t)
	stopped := legionAgentEntry("ses_cross_project_reviewer", "INFRA-7347", "reviewer")
	role := stopped.RoleToken
	agents := withLegionAgent(t, rig.cold, stopped)
	stateAnswering(t, agents, "test", false)
	if holder, err := rig.cold.registry.RoleHolder(role); err != nil || holder != "" {
		t.Fatalf("role %s is held by %q (%v), want nobody", role, holder, err)
	}
	key := rig.issueKey(t, "A message to another project's role")
	if !strings.HasPrefix(key, "TEST-") {
		t.Fatalf("the issue is %s, want an issue of TEST rather than the role's project infra", key)
	}
	const (
		body      = "Can the other project's reviewer explain this?"
		wantTopic = "notifications.role.INFRA.legion-infra-infra-7347-reviewer"
	)
	message := rig.roleMessage(t, key, role, body)
	rig.readRoleMessage(t, &message, "the cross-project role message to settle", settled)
	if delivery := message.Deliveries[0]; delivery.State != "sent" || delivery.SessionID != stopped.SessionID || delivery.Error != nil {
		t.Fatalf("message %s of %s to role:%s has delivery %+v, want sent to %s",
			message.ID, key, role, delivery, stopped.SessionID)
	}
	if sends := rig.sends.answered(); len(sends) != 0 {
		t.Fatalf("Dispatch made direct sends %+v, want the unheld role reached through /v1/messages/publish", sends)
	}
	count, data := handoffs(t, rig.cold.client, stopped.SessionID)
	if count != 1 {
		t.Fatalf("the listener stored %d hand-offs for %s, want the cross-project message's", count, stopped.SessionID)
	}
	handed := decodeHandoff(t, data)
	var envelope contracts.Envelope
	if err := json.Unmarshal(handed.Envelope, &envelope); err != nil {
		t.Fatalf("decode the cross-project message's envelope: %v", err)
	}
	if handed.Project != "infra" || handed.RoleToken != role || handed.TargetSession != stopped.SessionID {
		t.Fatalf("the hand-off is %+v, want role %s handed to %s under infra", handed, role, stopped.SessionID)
	}
	if handed.OriginalTopic != wantTopic || envelope.Topic != wantTopic {
		t.Fatalf("the listener received topic %q and handed off envelope topic %q for issue %s, want %q, the role's project rather than the issue's",
			handed.OriginalTopic, envelope.Topic, key, wantTopic)
	}
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message.ID}
	if envelope.Source != "dispatch" || envelope.SourceEventID != bus.DispatchPostEventID(post) || envelope.PayloadSummary != body ||
		!strings.Contains(envelope.Payload, key) {
		t.Fatalf("the hand-off carries %+v, want Dispatch's message %s about %s: %q", envelope, message.ID, key, body)
	}
	assertNothingKept(t, rig.cold.client, role)

	oldTopic := contracts.RoleTopicPrefix + role
	encoded, err := json.Marshal(map[string]any{
		"topic": oldTopic, "source": "dispatch", "message": "Legacy role topic control",
		"dispatch_post": post, "idempotency_key": "cross-project-legacy-topic-control",
	})
	if err != nil {
		t.Fatalf("encode the old-topic control: %v", err)
	}
	control := publishAs(rig.listener, encoded, "Bearer "+rig.issuer.token(t, rigDispatchPrincipal))
	if control.Code != http.StatusOK {
		t.Fatalf("the listener's old-topic control answered %d %s, want 200 handed off", control.Code, control.Body.String())
	}
	count, data = handoffs(t, rig.cold.client, stopped.SessionID)
	if count != 2 {
		t.Fatalf("the listener stored %d hand-offs after the old-topic control, want 2", count)
	}
	legacy := decodeHandoff(t, data)
	var legacyEnvelope contracts.Envelope
	if err := json.Unmarshal(legacy.Envelope, &legacyEnvelope); err != nil {
		t.Fatalf("decode the old-topic control's envelope: %v", err)
	}
	if legacy.OriginalTopic != oldTopic || legacyEnvelope.Topic != oldTopic {
		t.Fatalf("the old-topic control has topic %q and envelope topic %q, want %q",
			legacy.OriginalTopic, legacyEnvelope.Topic, oldTopic)
	}
	if legacy.OriginalTopic == wantTopic || legacyEnvelope.Topic == wantTopic {
		t.Fatalf("the old-topic control met the new topic expectation %q", wantTopic)
	}
}

func TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole(t *testing.T) {
	t.Parallel()
	dispatchstoretest.SkipWithoutDatabase(t)
	routeRig := func(t *testing.T) (*roleRouteRig, string) {
		t.Helper()
		rig := newRoleRouteRig(t)
		return rig, rig.issueKey(t, "Role-route sends")
	}

	t.Run("(1) a different session takes R: it receives each once, and its reply and its error callback are accepted", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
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
		t.Parallel()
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
		t.Parallel()
		rig := newRoleRouteRig(t)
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
		t.Parallel()
		rig, key := routeRig(t)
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
		if stored := rig.storedWith(t, contracts.LegacyAgentSubject(holder.id), "Moved message"); stored != 0 {
			t.Errorf("A's agent subject holds %d copies of the message kept for %s, want none", stored, role)
		}
		if got := rig.heard(t, holder, nil, "Moved message")["Moved message"]; len(got) != 0 {
			t.Errorf("A, which no longer holds %s, received the message %d times, want none", role, len(got))
		}
	})

	t.Run("(7) Dispatch with no identity refuses a send for R, naming the setting, and sends nothing unmarked; with its identity the same send is made", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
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
		if sent := rig.sends.answered()[before:]; len(sent) != 0 {
			t.Fatalf("a Dispatch with no identity made %d sends to the listener for the send for %s it refused (%+v), want none", len(sent), role, sent)
		}
		sent := rig.roleMessage(t, key, role, "Identity message")
		if got := sent.Deliveries[0]; got.State != "sent" || got.SessionID != holder.id || got.Error != nil {
			t.Fatalf("control: the send for %s from a Dispatch with its identity = %+v, want sent to %s", role, got, holder.id)
		}
		frames := rig.heard(t, holder, []string{"Identity message"}, "No-identity message")
		if unmarked := frames["No-identity message"]; len(unmarked) != 0 {
			t.Fatalf("the holder received %d copies of a send Dispatch refused, the first marked %q; want none", len(unmarked), roleOf(unmarked))
		}
		receivedOnce(t, holder, role, frames, "Identity message")
	})

	t.Run("(8) Dispatch resolved holder A and R's claim is gone before the send arrives: the send is refused 404 with code role_not_kept and nothing kept, R's wake is reported, and the attempt stays pending", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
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

		message := rig.releasedBeforeSend(t, key, role, "Released message")
		t.Cleanup(func() { rig.settleForTest(t, message) })
		awaitWake(t, wakes, wakeKindRole, role)
	})

	t.Run("(8a) R's claim is gone before Dispatch's send arrives and B takes R inside the hour: B receives the message once and the attempt is sent", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-released-taken"
		holder := rig.register(t, "ses_route_released_taken_a", "Holder A")
		rig.claim(t, holder.id, role)
		message, _ := rig.sendAfterRelease(t, key, role, "Taken message")
		next := rig.register(t, "ses_route_released_taken_b", "Holder B")
		rig.claim(t, next.id, role)
		rig.resumeAfter(t, message, 2*time.Minute, true)
		receivedOnce(t, next, role, rig.heard(t, next, []string{"Taken message"}), "Taken message")
		if state, failure := rig.attemptOf(t, message); state != "sent" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) once B holds %s, want sent", state, failure, role)
		}
	})

	t.Run("(8b) R's claim is gone before the send arrives and no session takes R: each try of the relay inside the hour sends again and keeps the attempt pending, and the first send past the hour settles it failed with the listener's reason", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-released-unclaimed"
		holder := rig.register(t, "ses_route_released_unclaimed_a", "Holder A")
		rig.claim(t, holder.id, role)
		message := rig.releasedBeforeSend(t, key, role, "Unclaimed message")

		requireEachNotKept(t, rig.resumeAfter(t, message, 2*time.Minute, false), role)
		if state, failure := rig.attemptOf(t, message); state != "pending" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) after a try inside the hour, want pending", state, failure)
		}
		requireEachNotKept(t, rig.resumeAfter(t, message, 61*time.Minute, true), role)
		state, failure := rig.attemptOf(t, message)
		if state != "failed" || failure == nil || !strings.Contains(*failure, "nothing was kept, because the send names no source_session") {
			t.Fatalf("the attempt is %s (error %v) after a try past the hour, want failed naming why nothing was kept", state, failure)
		}
	})

	t.Run("(8c) an off-route comment mention survives a holder gap or fails at its bound", func(t *testing.T) {
		t.Parallel()
		for _, recoverHolder := range []bool{true, false} {
			name := "the holder returns inside the hour"
			if !recoverHolder {
				name = "no holder returns inside the hour"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig, key := routeRig(t)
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
				backedOff := rig.awaitTry(t, "the relay to back the refused mention off", mentionTry, tried, comment.ID, "role:"+role)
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
					sent := rig.awaitTry(t, "the relay to settle the mention once B holds "+role, mentionTry, settled, comment.ID, "role:"+role)
					if got := sent.attempt; got.State != "sent" || got.Error != nil {
						t.Fatalf("after B claims the role: %s; want sent", sent)
					}
					return
				}
				failed := rig.awaitTry(t, "the relay to settle the mention past the hour", mentionTry, settled, comment.ID, "role:"+role)
				if got := failed.attempt; got.State != "failed" || got.Error == nil || !strings.Contains(*got.Error, "nothing was kept, because the send names no source_session") {
					t.Fatalf("after the hour: %s; want failed with the listener's reason", failed)
				}
			})
		}
	})

	t.Run("(9) a send for R that asks connected_only, whose claim names another session, is refused 409 and keeps nothing", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRouteRig(t)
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
		t.Parallel()
		rig := newRoleRouteRig(t)
		const role, text = "route-token-late", "Message sent once the token is there"
		holder := rig.register(t, "ses_route_token_late", "Holder")
		rig.claim(t, holder.id, role)
		path := filepath.Join(t.TempDir(), "dispatch-account-token")
		late, lateKey := rig.ownDispatch(t, rig.url, "Role-route sends before the token is there", func(input *dispatchapi.DepsInput) {
			presentAccountToken(input, path)
		})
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

func TestADispatchSendForARoleOnItsGoogleIdentityIsTriedAgainUntilTheMetadataServerAnswers(t *testing.T) {
	// Not parallel: t.Setenv sets GCE_METADATA_HOST for the whole process, since googleidentity
	rig := newRoleRouteRig(t)
	const role, text = "route-metadata-outage", "Message sent once the metadata server answers"
	holder := rig.register(t, "ses_route_metadata_outage", "Holder")
	rig.claim(t, holder.id, role)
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

func roleOf(frames []relayedFrame) string {
	if len(frames) == 0 {
		return ""
	}
	return frames[0].item.Role
}

func v1Routes(t *testing.T, d *listenerDeps) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	registerV1Routes(mux, d, rigMachineID, listenerRigLogger(t, "listener routes"))
	return mux
}
