package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func edgeTestProjects(t *testing.T) []string {
	t.Helper()
	if os.Getenv("LEGION_E6A_CONTROL_NO_EDGE") == "1" {
		return nil
	}
	return []string{"PRIV"}
}

type edgeTokenAnswer struct {
	Kind     string   `json:"kind"`
	Owner    string   `json:"owner"`
	TokenID  string   `json:"token_id"`
	Projects []string `json:"projects"`
}

type edgeRig struct {
	*relayRig
	projects []string
	handler  http.Handler
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
	tokens   map[string]string
	answers  map[string]edgeTokenAnswer
	lock     sync.Mutex
	admit    *agenttoken.Admission
	agents   *legionagents.Store
}

func newEdgeRig(t *testing.T) *edgeRig {
	t.Helper()
	return newEdgeRigServing(t, edgeTestProjects(t))
}

// newEdgeRigServing is the rig of a listener serving projects, whatever the test's environment
// says: none is a listener in no edge mode, which the rows that hold every listener use.
func newEdgeRigServing(t *testing.T, projects []string, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	return newEdgeRigServingWith(t, projects, nil, configureRelay...)
}

// newEdgeRigServingWith is newEdgeRigServing with options on the listener's client
// (newRelayRigUnownedWith).
func newEdgeRigServingWith(t *testing.T, projects []string, options []bus.ConnectOption, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	return newEdgeRigServingOn(t, projects, newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, options...), configureRelay...)
}

// newEdgeRigServingOn adds the edge's real admission and repository reader to a relay rig whose
// connections the caller opened: so its interest registry can use a proxy separate from its
// client, its relay can start with an edge grant's receipt family, so a relay socket answers its
// frames, or its session-consumer connection can take options of its own (relayRigOver).
func newEdgeRigServingOn(t *testing.T, projects []string, rig *relayRig, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	for _, configure := range configureRelay {
		configure(rig.relays)
	}
	// The publish route forwards a role message to its holder through the delivery config main
	// wires and records each confirmation, so the rows that publish to a held role need both.
	withPublishRoute(t, rig.deps)
	met := metrics.New()
	logger := rig.harness.config.logger
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1), legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	rig.deps.legionAgents = newLegionAgentRegistry(agents)
	edge := &edgeRig{relayRig: rig, projects: projects, agents: agents,
		tokens: make(map[string]string), answers: make(map[string]edgeTokenAnswer)}
	if len(projects) > 0 {
		if rig.deps.known == nil {
			rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
		}
		// Every edge listener runs with its grant (main.go): it keeps no role message for a next
		// holder, so a publish to a role no session holds is the 404, and its relays take over no
		// frame (takeOverFrame). The rig's role lane, rig.harness.config, stays the shared
		// listener's, which is where the role lane runs.
		grant, err := newEdgeGrant("test-machine", met)
		if err != nil {
			t.Fatalf("the edge's grant for %v: %v", projects, err)
		}
		rig.deps.delivery.edge = grant
		rig.relays.cfg.edge = grant
		dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/whoami" {
				http.NotFound(w, r)
				return
			}
			raw, _ := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
			edge.lock.Lock()
			answer, ok := edge.answers[raw]
			edge.lock.Unlock()
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(answer)
		}))
		t.Cleanup(dispatch.Close)
		edge.admit = agenttoken.New(agenttoken.Options{DispatchURL: dispatch.URL, HTTPClient: dispatch.Client()})
	}
	rig.relays.setOwned(true)
	edge.broker = ciphertokentest.NewStubBroker(t)
	edge.caller = ciphertokentest.NewCaller(t)
	edge.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, edge.broker), edgeTokens: edge.admit, logger: logger}, rig.mux)
	return edge
}

// edgeOn reports whether the rig's listener is in edge mode: false under the control.
func (r *edgeRig) edgeOn() bool { return len(r.projects) > 0 }

// personToken supplies a personal edge token, or a broker token for a shared listener.
func (r *edgeRig) personToken(session string, projects ...string) string {
	if r.edgeOn() {
		r.lock.Lock()
		defer r.lock.Unlock()
		raw, ok := r.tokens[session]
		if !ok {
			raw = testAgentToken()
			r.tokens[session] = raw
		}
		r.answers[raw] = edgeTokenAnswer{Kind: "agent", Owner: "outside@example.com", TokenID: "token-" + session, Projects: append([]string{}, projects...)}
		return raw
	}
	return r.sharedPersonToken(session, projects...)
}

func (r *edgeRig) sharedPersonToken(session string, projects ...string) string {
	token := "access-token-of-" + session
	answer := sessionAnswer(session, "outside@example.com", r.caller.JKT())
	answer.Projects = slices.Sorted(slices.Values(projects))
	r.broker.Says(token, answer)
	return token
}

// namedToken is a named project's token for session: an operator's entry's, its one project.
func (r *edgeRig) namedToken(session, project string) string {
	if r.edgeOn() {
		return r.personToken(session, project)
	}
	token := "named-token-of-" + session
	answer := sessionAnswer(session, "outside@example.com", r.caller.JKT())
	answer.ProjectScope = ciphertoken.ProjectScopeNamed
	answer.Projects = []string{project}
	r.broker.Says(token, answer)
	return token
}

// call sends one request through the whole stack: the credential, then the route.
func (r *edgeRig) call(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, r.request(t, method, token, path, body))
	return recorder
}

func (r *edgeRig) request(t *testing.T, method, token, path, body string) *http.Request {
	t.Helper()
	if !r.edgeOn() {
		return brokerTokenRequest(t, r.caller, method, path, token, body)
	}
	return edgeAgentRequest(method, token, path, body)
}

func edgeAgentRequest(method, token, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:9020"
	r.Header.Set("Authorization", bearerPrefix+token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func testAgentToken() string {
	var data [32]byte
	rand.Read(data[:])
	return "dsp_" + base64.RawURLEncoding.EncodeToString(data[:])
}

func (r *edgeRig) standIn(t *testing.T, sessionID string) *sessionStandIn {
	t.Helper()
	if !r.edgeOn() {
		return startSessionStandIn(t, r.url, sessionID, answerDone)
	}
	subject, err := bus.EdgeDeliverSubject("token-"+sessionID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return startSessionStandInSubject(t, testnats.Connect(t, r.url), sessionID, subject, answerDone)
}

func (r *edgeRig) placeBoundElsewhere(t *testing.T, id string, projects []string, topics ...string) {
	t.Helper()
	if !r.edgeOn() {
		r.placeElsewhereFollowing(t, id, projects, topics...)
		return
	}
	r.personToken(id, projects...)
	entry := session.SessionEntry{
		MachineID: "shared-listener", Projects: projects, SelfSubscribed: true, Title: id,
		Edge: session.NewEdgeBinding("token-"+id, "outside@example.com", time.Now().UnixMilli()),
	}
	if _, revision, err := r.deps.sessions.ReserveRegistration(t.Context(), id, entry, func() error { return nil }, nil); err != nil || revision == 0 {
		t.Fatalf("bind previous session %s: revision %d, error %v", id, revision, err)
	}
	entry.Delivery = session.DeliveryConsumer
	if _, _, err := r.deps.sessions.PutWithin(t.Context(), id, entry, nil); err != nil {
		t.Fatalf("settle previous session %s: %v", id, err)
	}
	if _, err := r.deps.registry.Upsert(store.Interest{SessionID: id, MachineID: entry.MachineID}, append(topics, contracts.LegacyAgentSubject(id))); err != nil {
		t.Fatalf("store previous interests %s: %v", id, err)
	}
}

// subscribe registers session under token for consumer delivery, following topics.
func (r *edgeRig) subscribe(t *testing.T, token, session string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return r.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...))
}

// placeElsewhere writes session's entry as another listener's registration under a token listing
// projects would, and its interest row, so the edge's reads find a session it did not register.
func (r *edgeRig) placeElsewhere(t *testing.T, sessionID string, projects ...string) {
	t.Helper()
	if projects == nil {
		projects = []string{}
	}
	if err := r.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Title: sessionID, Projects: projects}); err != nil {
		t.Fatalf("register %s elsewhere: %v", sessionID, err)
	}
	if _, err := r.deps.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "shared-listener"}, []string{contracts.LegacyAgentSubject(sessionID)}); err != nil {
		t.Fatalf("write %s's interest row: %v", sessionID, err)
	}
}

// placeElsewhereFollowing is placeElsewhere of a session whose interest row another listener
// stored with topics beside its agent subject.
func (r *edgeRig) placeElsewhereFollowing(t *testing.T, sessionID string, projects []string, topics ...string) {
	t.Helper()
	r.placeElsewhere(t, sessionID, projects...)
	if _, err := r.deps.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "shared-listener"}, topics); err != nil {
		t.Fatalf("write %s's interest row with %v: %v", sessionID, topics, err)
	}
}

// storeGithubEvent stores a GitHub event of repository, owner/name as GitHub writes it, on the
// subject the intake publishes it on with kind after the repository, its payload naming the
// repository as every GitHub event's payload does (contracts' githubPayload), and returns it.
func (r *edgeRig) storeGithubEvent(t *testing.T, repository, kind string) contracts.Envelope {
	t.Helper()
	owner, name, _ := strings.Cut(repository, "/")
	subject := contracts.GithubRepositoryPrefix(owner, name) + "." + kind
	item := listenerTestEnvelope(subject, "edge-github-"+id.New())
	item.Source = "github"
	item.Payload = fmt.Sprintf(`{"kind":"pr","action":"opened","repo":%q}`, repository)
	if _, err := r.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a GitHub event of %s on %s: %v", repository, subject, err)
	}
	return item
}

// edgeAnswer is what a row reads of an edge refusal (listenerwire.EdgeRefusal).
type edgeAnswer struct {
	Reason  string   `json:"reason"`
	Error   string   `json:"error"`
	Refused []string `json:"refused"`
}

// requireEdgeRefusal fails the test unless recorder is status with reason, naming what was asked,
// and returns the refusal.
func requireEdgeRefusal(t *testing.T, recorder *httptest.ResponseRecorder, status int, reason, asked string) edgeAnswer {
	t.Helper()
	var answer edgeAnswer
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	if recorder.Code != status || answer.Reason != reason {
		t.Errorf("%s: status %d reason %q (%s), want %d %s", asked, recorder.Code, answer.Reason, strings.TrimSpace(recorder.Body.String()), status, reason)
	}
	return answer
}

// requireTopicRefusal is requireEdgeRefusal of a registration, whose refusal names exactly the
// refused topics.
func requireTopicRefusal(t *testing.T, recorder *httptest.ResponseRecorder, reason string, refused ...string) {
	t.Helper()
	answer := requireEdgeRefusal(t, recorder, http.StatusForbidden, reason, fmt.Sprintf("a registration refused for %v", refused))
	if recorder.Code == http.StatusForbidden && !slices.Equal(answer.Refused, refused) {
		t.Errorf("the refusal names refused %v (%s), want exactly %v", answer.Refused, strings.TrimSpace(recorder.Body.String()), refused)
	}
}

// requireStatus fails the test unless recorder is status, naming what was asked.
func requireStatus(t *testing.T, recorder *httptest.ResponseRecorder, status int, asked string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("%s: status %d (%s), want %d", asked, recorder.Code, strings.TrimSpace(recorder.Body.String()), status)
	}
}

// requireRoleKeys fails the test unless each claim key of want is held by its session.
func requireRoleKeys(t *testing.T, rig *edgeRig, want map[string]string) {
	t.Helper()
	for key, holder := range want {
		claim, err := rig.deps.registry.RoleClaim(t.Context(), key)
		if err != nil || claim.HolderSessionID != holder {
			t.Errorf("the claim keyed %s names %q (%v), want %s", key, claim.HolderSessionID, err, holder)
		}
	}
}

// requireRoleHolder fails the test unless GET /v1/roles/<role> answers holder.
func requireRoleHolder(t *testing.T, rig *edgeRig, token, role, holder string) {
	t.Helper()
	recorder := rig.call(t, http.MethodGet, token, "/v1/roles/"+role, "")
	requireStatus(t, recorder, http.StatusOK, "GET /v1/roles/"+role)
	var answer listenerwire.RoleHolder
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Holder != holder {
		t.Fatalf("GET /v1/roles/%s answers %s (%v), want holder %s", role, recorder.Body.String(), err, holder)
	}
}

// publishToHeldRole publishes one message to topic, a role's lane, as sender and requires the
// route to answer that the holder took it; it returns the envelope the answer names.
func publishToHeldRole(t *testing.T, rig *edgeRig, token, sender, topic string) contracts.Envelope {
	t.Helper()
	body := fmt.Sprintf(`{"topic":%q,"message":"for the role's holder","source":"agent","source_session":%q}`, topic, sender)
	recorder := rig.call(t, http.MethodPost, token, "/v1/messages/publish", body)
	requireStatus(t, recorder, http.StatusOK, "a publish to "+topic)
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the publish answer %s: %v", recorder.Body.String(), err)
	}
	return answer.Envelope
}

// requireTopicsHidden fails the test unless GET /v1/sessions and GET /v1/registry/<sessionID>,
// each asked with token, show sessionID and none of hidden among its topics; it returns the
// topics the registry read shows.
func requireTopicsHidden(t *testing.T, rig *edgeRig, token, sessionID string, hidden ...string) []string {
	t.Helper()
	listed := rig.call(t, http.MethodGet, token, "/v1/sessions", "")
	requireStatus(t, listed, http.StatusOK, "GET /v1/sessions")
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(listed.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode %s: %v", listed.Body.String(), err)
	}
	found := false
	for _, row := range rows {
		if row.SessionID != sessionID {
			continue
		}
		found = true
		for _, topic := range row.Topics {
			if slices.Contains(hidden, topic) {
				t.Errorf("GET /v1/sessions shows %s following %s, a topic of no project of the reader's", sessionID, topic)
			}
		}
	}
	if !found {
		t.Errorf("GET /v1/sessions lists no %s: %s", sessionID, listed.Body.String())
	}
	one := rig.call(t, http.MethodGet, token, "/v1/registry/"+sessionID, "")
	requireStatus(t, one, http.StatusOK, "GET /v1/registry/"+sessionID)
	var info listenerwire.SessionInfo
	if err := json.Unmarshal(one.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode %s: %v", one.Body.String(), err)
	}
	for _, topic := range info.Topics {
		if slices.Contains(hidden, topic) {
			t.Errorf("GET /v1/registry/%s shows the topic %s, of no project of the reader's", sessionID, topic)
		}
	}
	return info.Topics
}

// storedEdgeSessionEntry is sessionID's entry as the session bucket holds it, read through a handle
// of the rig client's own, so the read caches nothing in any registry.
func storedEdgeSessionEntry(t *testing.T, rig *edgeRig, sessionID string) session.SessionEntry {
	t.Helper()
	entry, _ := storedEdgeSessionRecord(t, rig, sessionID)
	return entry
}

// storedEdgeSessionRecord is storedEdgeSessionEntry with the bucket revision the entry was read at,
// which every write of the entry moves on, so a row tells a write from none by the revision and
// not by a clock.
func storedEdgeSessionRecord(t *testing.T, rig *edgeRig, sessionID string) (session.SessionEntry, uint64) {
	t.Helper()
	sessions, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	stored, err := sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's session entry: %v", sessionID, err)
	}
	entry, err := session.DecodeEntry(sessionID, stored.Value())
	if err != nil {
		t.Fatalf("decode %s's session entry: %v", sessionID, err)
	}
	return entry, stored.Revision()
}

// registrationWarnings is the warnings of answer, a registration's 200
// (listenerwire.SubscribeResponse).
func registrationWarnings(t *testing.T, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	var registered listenerwire.SubscribeResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", answer.Body.String(), err)
	}
	return registered.Warnings
}

// requireWarning fails the test unless one of warnings, a registration's, begins with prefix.
func requireWarning(t *testing.T, warnings []string, prefix string) {
	t.Helper()
	if !slices.ContainsFunc(warnings, func(warning string) bool { return strings.HasPrefix(warning, prefix) }) {
		t.Errorf("the registration's warnings %q name nothing beginning %q", warnings, prefix)
	}
}

// requireUnknownSession fails the test unless recorder is the 404 of a session no listener has
// heard of (unknownSession): no last registration and no state of the session's own.
func requireUnknownSession(t *testing.T, recorder *httptest.ResponseRecorder, asked string) {
	t.Helper()
	var refusal listenerwire.NoLiveSessionRefusal
	_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
	if recorder.Code != http.StatusNotFound || refusal.LastSeen != 0 || refusal.State != session.Gone || !strings.Contains(refusal.Error, "does not know when it last registered") {
		t.Errorf("%s: status %d (%s), want the 404 of a session no listener has heard of", asked, recorder.Code, strings.TrimSpace(recorder.Body.String()))
	}
}

// edgeLogLines is each line of output, a listener's JSON log (logging.NewWithWriter), at level
// whose message begins with prefix, decoded. A line that is no JSON is passed over.
func edgeLogLines(output, level, prefix string) []map[string]any {
	var lines []map[string]any
	for line := range strings.SplitSeq(output, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		if message, _ := record["msg"].(string); record["level"] == level && strings.HasPrefix(message, prefix) {
			lines = append(lines, record)
		}
	}
	return lines
}

// edgeSessionLogLines is each line of edgeLogLines(output, level, prefix) whose session_id is
// sessionID.
func edgeSessionLogLines(output, level, prefix, sessionID string) []map[string]any {
	return slices.DeleteFunc(edgeLogLines(output, level, prefix), func(line map[string]any) bool {
		return line["session_id"] != sessionID
	})
}

// requireLoggedTime fails the test unless the attribute key of line, a decoded log line
// (edgeLogLines), is the time want.
func requireLoggedTime(t *testing.T, line map[string]any, key string, want time.Time) {
	t.Helper()
	text, _ := line[key].(string)
	got, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || !got.Equal(want) {
		t.Errorf("the line %q has %s %q, want %s", line["msg"], key, text, want.Format(time.RFC3339Nano))
	}
}
