package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func edgeTestProjects(t *testing.T) []string {
	t.Helper()
	raw, set := os.LookupEnv("ENVOY_EDGE_PROJECTS")
	if !set {
		return []string{"PRIV"}
	}
	projects, err := oauthwire.ParseProjects(strings.ReplaceAll(raw, ",", " "))
	if err != nil {
		t.Fatalf("ENVOY_EDGE_PROJECTS=%q: %v", raw, err)
	}
	if raw != "" && len(projects) == 0 {
		t.Fatalf("ENVOY_EDGE_PROJECTS=%q names no project, and the listener refuses to start on it; set it empty for the edge-off control", raw)
	}
	t.Logf("ENVOY_EDGE_PROJECTS=%q: the listener serves %v (edge mode %t)", raw, projects, len(projects) > 0)
	return projects
}

func edgeRepositoryFixture() map[string][]string {
	return map[string][]string{"PRIV": {"acme/pub", "acme/two"}, "INFRA": {"acme/priv"}}
}

const edgeAccountToken = "listener-account-token"

type repositoryStandIn struct {
	server  *httptest.Server
	serves  []string
	mu      sync.Mutex
	answers map[string][]string
	status  int
	outage  *unreadablekeysettest.Answer
	calls   atomic.Int64
	bearers []string
}

func newRepositoryStandIn(t *testing.T, serves []string, answers map[string][]string) *repositoryStandIn {
	t.Helper()
	stand := &repositoryStandIn{serves: serves, answers: answers}
	stand.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != edgeRepositoriesPath {
			http.NotFound(w, r)
			return
		}
		stand.calls.Add(1)
		stand.mu.Lock()
		stand.bearers = append(stand.bearers, r.Header.Get("Authorization"))
		status, outage, answers, serves := stand.status, stand.outage, stand.answers, stand.serves
		stand.mu.Unlock()
		project := r.URL.Query().Get("project")
		if outage != nil {
			outage.Write(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case status != 0:
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"code":"REPOSITORIES_UNKNOWN","error":"the stand-in answers %d"}`, status)
		case !slices.Contains(serves, project):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"PROJECT_NOT_LISTED","error":"the caller's edge-listener entry does not list this project"}`))
		default:
			repositories := answers[project]
			if repositories == nil {
				repositories = []string{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"project": project, "repositories": repositories})
		}
	}))
	t.Cleanup(stand.server.Close)
	return stand
}

func (s *repositoryStandIn) answer(project string, repositories ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answers := make(map[string][]string, len(s.answers))
	for key, value := range s.answers {
		answers[key] = value
	}
	answers[project] = repositories
	s.answers = answers
}

func (s *repositoryStandIn) serve(projects ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serves = projects
}

func (s *repositoryStandIn) failWith(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func (s *repositoryStandIn) replay(outage *unreadablekeysettest.Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outage = outage
}

func keySetOutage(t *testing.T, retryAfter string) *unreadablekeysettest.Answer {
	t.Helper()
	outage := unreadablekeysettest.Read(t).JSONRoute.Asking(retryAfter)
	return &outage
}

func (s *repositoryStandIn) lastBearer() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.bearers) == 0 {
		return ""
	}
	return s.bearers[len(s.bearers)-1]
}

type edgeClock struct{ ahead atomic.Int64 }

func (c *edgeClock) now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func (c *edgeClock) advance(d time.Duration) { c.ahead.Add(int64(d)) }

type edgeRig struct {
	*relayRig
	projects     []string
	handler      http.Handler
	broker       *ciphertokentest.StubBroker
	caller       *ciphertokentest.Caller
	repositories *repositoryStandIn
	reader       *edgeRepositories
	clock        *edgeClock
	met          *metrics.Registry
	agents       *legionagents.Store
	ticks        chan time.Time
}

func newEdgeRig(t *testing.T) *edgeRig {
	t.Helper()
	return newEdgeRigServing(t, edgeTestProjects(t))
}

func newEdgeRigServing(t *testing.T, projects []string, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	return newEdgeRigServingWith(t, projects, nil, configureRelay...)
}

func newEdgeRigServingWith(t *testing.T, projects []string, options []bus.ConnectOption, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	return newEdgeRigServingOn(t, projects, newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, options...), configureRelay...)
}

func newEdgeRigServingOn(t *testing.T, projects []string, rig *relayRig, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	for _, configure := range configureRelay {
		configure(rig.relays)
	}
	withPublishRoute(t, rig.deps)
	met := metrics.New()
	stand := newRepositoryStandIn(t, []string{"PRIV"}, edgeRepositoryFixture())
	clock := &edgeClock{}
	logger := rig.harness.config.logger
	reader := newEdgeRepositories(stand.server.URL, listenerBrokerAccount(edgeAccountToken), projects, newEdgeWithheldCounter(met), logger)
	reader.now = clock.now
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1), legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	rig.deps.legionAgents = newLegionAgentRegistry(agents)
	edge := &edgeRig{relayRig: rig, projects: projects, met: met, repositories: stand, reader: reader, clock: clock,
		agents: agents, ticks: make(chan time.Time)}
	if len(projects) > 0 {
		grant, err := newEdgeGrant("test-machine", projects, met)
		if err != nil {
			t.Fatalf("the edge's grant for %v: %v", projects, err)
		}
		rig.deps.delivery.edge = grant
		rig.relays.cfg.edge = grant
		rig.deps.repositories = reader
		rig.relays.repositories = reader
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			runEdgeRepositories(ctx, rig.deps, "test-machine", edge.ticks)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
	}
	rig.relays.setOwned(true)
	edge.broker = ciphertokentest.NewStubBroker(t)
	edge.caller = ciphertokentest.NewCaller(t)
	edge.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, edge.broker), edgeProjects: projects, logger: logger}, rig.mux)
	return edge
}

func (r *edgeRig) edgeOn() bool { return len(r.projects) > 0 }

func (r *edgeRig) tick(t *testing.T) {
	t.Helper()
	if !r.edgeOn() {
		return
	}
	before := r.reader.passes.Load()
	select {
	case r.ticks <- time.Now():
	case <-time.After(listenerWaitBound(t)):
		t.Fatal("the repository refresh loop took no tick in time")
	}
	testwait.Eventually(t, "the repository refresh pass to finish", func() bool { return r.reader.passes.Load() > before })
}

func (r *edgeRig) personToken(session string, projects ...string) string {
	token := "access-token-of-" + session
	answer := sessionAnswer(session, "outside@example.com", r.caller.JKT())
	answer.Projects = slices.Sorted(slices.Values(projects))
	r.broker.Says(token, answer)
	return token
}

func (r *edgeRig) namedToken(session, project string) string {
	return r.namedTokenAt(session, time.Now().UnixMilli(), project)
}

func (r *edgeRig) namedTokenAt(session string, checked int64, project string) string {
	token := "named-token-of-" + session
	answer := sessionAnswer(session, "outside@example.com", r.caller.JKT())
	answer.ProjectScope = ciphertoken.ProjectScopeNamed
	answer.Projects = []string{project}
	answer.ProjectsCheckedAt = checked
	r.broker.Says(token, answer)
	return token
}

func (r *edgeRig) call(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, brokerTokenRequest(t, r.caller, method, path, token, body))
	return recorder
}

func (r *edgeRig) callBesideStall(t *testing.T, began *testwait.Stream[stalledRead], method, token, path, body string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := brokerTokenRequest(t, r.caller, method, path, token, body)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		r.handler.ServeHTTP(recorder, request)
		answered <- recorder
		began.Add(stalledRead{})
	}()
	return answered
}

func (r *edgeRig) subscribe(t *testing.T, token, session string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return r.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...))
}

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

func (r *edgeRig) placeElsewhereFollowing(t *testing.T, sessionID string, projects []string, topics ...string) {
	t.Helper()
	r.placeElsewhere(t, sessionID, projects...)
	if _, err := r.deps.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "shared-listener"}, topics); err != nil {
		t.Fatalf("write %s's interest row with %v: %v", sessionID, topics, err)
	}
}

func leaderReadUnanswered(sessionID string) error {
	return fmt.Errorf("read session %s from the bucket's stream leader: %w", sessionID, errors.New("nats: no responders available for request"))
}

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

func (r *edgeRig) withheld(t *testing.T, reason string) int64 {
	t.Helper()
	return withheldOn(t, r.met, reason)
}

func withheldOn(t *testing.T, met *metrics.Registry, reason string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return counterValue(t, recorder.Body.String(), `envoy_edge_github_withheld_total{reason="`+reason+`"}`)
}

type edgeAnswer struct {
	Reason  string   `json:"reason"`
	Error   string   `json:"error"`
	Refused []string `json:"refused"`
}

func requireEdgeRefusal(t *testing.T, recorder *httptest.ResponseRecorder, status int, reason, asked string) edgeAnswer {
	t.Helper()
	var answer edgeAnswer
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	if recorder.Code != status || answer.Reason != reason {
		t.Errorf("%s: status %d reason %q (%s), want %d %s", asked, recorder.Code, answer.Reason, strings.TrimSpace(recorder.Body.String()), status, reason)
	}
	return answer
}

func requireTopicRefusal(t *testing.T, recorder *httptest.ResponseRecorder, reason string, refused ...string) {
	t.Helper()
	answer := requireEdgeRefusal(t, recorder, http.StatusForbidden, reason, fmt.Sprintf("a registration refused for %v", refused))
	if recorder.Code == http.StatusForbidden && !slices.Equal(answer.Refused, refused) {
		t.Errorf("the refusal names refused %v (%s), want exactly %v", answer.Refused, strings.TrimSpace(recorder.Body.String()), refused)
	}
}

func requireStatus(t *testing.T, recorder *httptest.ResponseRecorder, status int, asked string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("%s: status %d (%s), want %d", asked, recorder.Code, strings.TrimSpace(recorder.Body.String()), status)
	}
}

func requireRoleKeys(t *testing.T, rig *edgeRig, want map[string]string) {
	t.Helper()
	for key, holder := range want {
		claim, err := rig.deps.registry.RoleClaim(t.Context(), key)
		if err != nil || claim.HolderSessionID != holder {
			t.Errorf("the claim keyed %s names %q (%v), want %s", key, claim.HolderSessionID, err, holder)
		}
	}
}

func requireRoleHolder(t *testing.T, rig *edgeRig, token, role, holder string) {
	t.Helper()
	recorder := rig.call(t, http.MethodGet, token, "/v1/roles/"+role, "")
	requireStatus(t, recorder, http.StatusOK, "GET /v1/roles/"+role)
	var answer listenerwire.RoleHolder
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Holder != holder {
		t.Fatalf("GET /v1/roles/%s answers %s (%v), want holder %s", role, recorder.Body.String(), err, holder)
	}
}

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

func storedEdgeSessionEntry(t *testing.T, rig *edgeRig, sessionID string) session.SessionEntry {
	t.Helper()
	entry, _ := storedEdgeSessionRecord(t, rig, sessionID)
	return entry
}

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
	var entry session.SessionEntry
	if err := json.Unmarshal(stored.Value(), &entry); err != nil {
		t.Fatalf("decode %s's session entry %s: %v", sessionID, stored.Value(), err)
	}
	return entry, stored.Revision()
}

func registrationWarnings(t *testing.T, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	var registered listenerwire.SubscribeResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", answer.Body.String(), err)
	}
	return registered.Warnings
}

func requireWarning(t *testing.T, warnings []string, prefix string) {
	t.Helper()
	if !slices.ContainsFunc(warnings, func(warning string) bool { return strings.HasPrefix(warning, prefix) }) {
		t.Errorf("the registration's warnings %q name nothing beginning %q", warnings, prefix)
	}
}

func requireUnknownSession(t *testing.T, recorder *httptest.ResponseRecorder, asked string) {
	t.Helper()
	var refusal listenerwire.NoLiveSessionRefusal
	_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
	if recorder.Code != http.StatusNotFound || refusal.LastSeen != 0 || refusal.State != session.Gone || !strings.Contains(refusal.Error, "does not know when it last registered") {
		t.Errorf("%s: status %d (%s), want the 404 of a session no listener has heard of", asked, recorder.Code, strings.TrimSpace(recorder.Body.String()))
	}
}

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

func edgeSessionLogLines(output, level, prefix, sessionID string) []map[string]any {
	return slices.DeleteFunc(edgeLogLines(output, level, prefix), func(line map[string]any) bool {
		return line["session_id"] != sessionID
	})
}

func requireLoggedTime(t *testing.T, line map[string]any, key string, want time.Time) {
	t.Helper()
	text, _ := line[key].(string)
	got, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || !got.Equal(want) {
		t.Errorf("the line %q has %s %q, want %s", line["msg"], key, text, want.Format(time.RFC3339Nano))
	}
}

// Witness for review finding 2 at 540642393339: on an edge listener, a registration the
// fence refuses leaves the edge admission of the newer registration of its session as it stood.
// Control: a registration above the stored order is applied and admits its own token's projects.
func TestARegistrationTheFenceRefusesLeavesTheNewerEdgeAdmission(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_admission_fence"
	for _, tc := range []struct {
		name   string
		order  uint64
		status int
		want   []string
	}{
		{name: "a registration at 5 after one at 6 is refused and leaves the admission of the one at 6", order: 5, status: http.StatusConflict, want: []string{"INFRA", "PRIV"}},
		{name: "control: a registration at 7 after one at 6 is applied and admits its own projects", order: 7, status: http.StatusOK, want: []string{"PRIV"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			token := func(name string, projects ...string) string {
				issued := name + "-token-of-" + sessionID
				answer := sessionAnswer(sessionID, "outside@example.com", rig.caller.JKT())
				answer.Projects = slices.Sorted(slices.Values(projects))
				rig.broker.Says(issued, answer)
				return issued
			}
			register := func(issued string, order uint64) *httptest.ResponseRecorder {
				body, err := json.Marshal(map[string]any{"session_id": sessionID, "self_subscribed": true, "topics": []string{},
					"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "interest_order": order})
				if err != nil {
					t.Fatalf("encode the registration at order %d: %v", order, err)
				}
				return rig.call(t, http.MethodPost, issued, "/v1/interests/subscribe", string(body))
			}
			admitted := func() []string {
				projects, ok := rig.deps.consumers.admissions.of(sessionID)
				if !ok {
					return nil
				}
				return slices.Sorted(slices.Values(projects))
			}
			requireStatus(t, register(token("newer", "PRIV", "INFRA"), 6), http.StatusOK, "the registration at order 6 with a token of PRIV and INFRA")
			if got := admitted(); !slices.Equal(got, []string{"INFRA", "PRIV"}) {
				t.Fatalf("after the registration at order 6 the edge admits %s to %v, want [INFRA PRIV]", sessionID, got)
			}
			answer := register(token("older", "PRIV"), tc.order)
			if answer.Code != tc.status {
				t.Fatalf("the registration at order %d with a token of PRIV answered %d (%s), want %d", tc.order, answer.Code, answer.Body.String(), tc.status)
			}
			if got := admitted(); !slices.Equal(got, tc.want) {
				t.Fatalf("after the registration at order %d (answered %d) the edge admits %s to %v, want %v", tc.order, answer.Code, sessionID, got, tc.want)
			}
		})
	}
}
