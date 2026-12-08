package main

// edge_rig_test.go is the test rig of a listener's hold of a session to some projects
// (project_scope.go): the listener on a real bus, holding each session whose broker token's person
// limited-members names to the projects it names for that person (withLimitedHold), and the
// helpers the rows of that hold share (edge_mode_test.go, edge_roles_test.go and the rows beside
// them). An edge-forwarded agent token's session is held by the same rules (withAgentHold,
// edge_bound.go); its own rows run the listener's processes (edge_session_bound_live_test.go and
// the TestEdge rows beside it).

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

// edgeAccountToken is the stand-in broker account token a shared listener's broker settings name
// (ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE) in the rows that start one beside an edge.
const edgeAccountToken = "listener-account-token"

// edgeClock is the clock a view of envoy_private_projects dates its confirmations by
// (privateRig): the real one, moved on by what a row adds, so a row ages a confirmation past its
// life without waiting it out.
type edgeClock struct{ ahead atomic.Int64 }

func (c *edgeClock) now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func (c *edgeClock) advance(d time.Duration) { c.ahead.Add(int64(d)) }

// edgeRig is a listener's /v1 holding its sessions as a deployment's does, every piece real but
// the broker: the routes and session relays over the in-process server (relayRig), the
// broker-token credential behind apiAuth, the listener's view of envoy_private_projects over a
// bucket of the rig's own, which every copy of the delivery configuration reads as main wires it,
// and the broker's introspection stub. On a held rig each token's person is a limited member that
// limited-members holds to the projects the token lists (personToken, namedToken), every project
// public, so apiAuth holds each request to those projects (withLimitedHold) and the relay holds
// each frame of the session to them (limitedFrameVerdict): the projects a session is held to are
// its token's, as each row names them. A rig that holds nothing (newEdgeRigHolding with held
// false) is the control, a listener whose view names no limited member, which answers as every
// listener does.
type edgeRig struct {
	*relayRig
	held    bool
	handler http.Handler
	broker  *ciphertokentest.StubBroker
	caller  *ciphertokentest.Caller
	view    *privateProjects
	bucket  natsgo.KeyValue
	agents  *legionagents.Store
	// t is the test that built the rig, which a token's write of limited-members reports a
	// failure to (limit).
	t *testing.T

	membersMu sync.Mutex
	// members is limited-members as the rig last wrote it: each held token's person and its
	// token's projects.
	members map[string][]string
}

// newEdgeRig is the rig of a listener that holds each token's session to the token's projects.
func newEdgeRig(t *testing.T) *edgeRig {
	t.Helper()
	return newEdgeRigHolding(t, true)
}

// newEdgeRigHolding is the rig of a listener that holds each token's session to the token's
// projects when held is set, and holds no session otherwise: its view of the bucket names no
// limited member, as every listener's that serves no limited member does. Each of configureRelay
// runs on the session relays before they own the durable binding, so a row sets their clock.
func newEdgeRigHolding(t *testing.T, held bool, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	return newEdgeRigHoldingWith(t, held, nil, configureRelay...)
}

// newEdgeRigHoldingWith is newEdgeRigHolding with options on the listener's client
// (newRelayRigUnownedWith).
func newEdgeRigHoldingWith(t *testing.T, held bool, options []bus.ConnectOption, configureRelay ...func(*sessionRelays)) *edgeRig {
	t.Helper()
	rig := newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, options...)
	for _, configure := range configureRelay {
		configure(rig.relays)
	}
	// The publish route forwards a role message to its holder through the delivery config main
	// wires and records each confirmation, so the rows that publish to a held role need both.
	withPublishRoute(t, rig.deps)
	logger := rig.harness.config.logger
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1), legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	rig.deps.legionAgents = newLegionAgentRegistry(agents)
	edge := &edgeRig{relayRig: rig, held: held, agents: agents, t: t, members: map[string][]string{}}

	// The bucket the view reads, created empty as Dispatch creates it, and the view on every copy
	// of the delivery configuration, set before the relays own the durable binding and followed by
	// them, as main.go and newPrivateRig wire it.
	edge.bucket = testnats.CreateKeyValueOn(t, rig.harness.client.Conn, privatebucket.KeyValueConfig(1))
	edge.view = newPrivateProjects(logger)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		edge.view.end(ctx)
	})
	rig.deps.delivery.privateProjects = edge.view
	rig.relays.cfg.privateProjects = edge.view
	rig.deps.consumers.privateProjects = edge.view
	rig.relays.followPrivateProjects()
	rig.harness.config.privateProjects = edge.view
	rig.harness.config = wireTestRoleForwarder(t, rig.harness.config)
	rig.harness.handler = durableTestHandler(t, rig.harness.config)
	rig.harness.coreHandler = coreNATSDeliveryHandler(rig.harness.config)
	edge.view.start(rig.harness.client)
	testwait.Receive(t, "the view's first answer of the bucket", edge.view.answeredCh())
	testwait.Eventually(t, "the view of the bucket to be current", func() bool {
		edge.view.mu.Lock()
		defer edge.view.mu.Unlock()
		return edge.view.currentLocked()
	})
	rig.relays.setOwned(true)

	edge.broker = ciphertokentest.NewStubBroker(t)
	edge.caller = ciphertokentest.NewCaller(t)
	edge.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, edge.broker), privateProjects: edge.view, logger: logger}, rig.mux)
	return edge
}

// edgeOn reports whether the rig's listener holds its sessions: false under the control.
func (r *edgeRig) edgeOn() bool { return r.held }

// personOf is the person session's tokens act for: one of the session's own, so the projects
// limited-members holds it to are its token's alone.
func personOf(session string) string {
	return strings.ToLower("outside-" + session + "@example.com")
}

// limit makes person, on a held rig, a limited member held to projects: the rig writes
// limited-members naming every person it has held so far, and waits until the view has applied
// that write, so the token's next request is held to projects. A write or a wait that fails fails
// the test that built the rig.
func (r *edgeRig) limit(person string, projects []string) {
	if !r.held {
		return
	}
	r.membersMu.Lock()
	defer r.membersMu.Unlock()
	r.members[person] = slices.Clone(projects)
	data, err := privatebucket.Encode(privatebucket.NewLimitedMembers(maps.Clone(r.members)), r.harness.client.Conn.MaxPayload())
	if err != nil {
		r.t.Errorf("encode limited-members holding %s to %v: %v", person, projects, err)
		return
	}
	revision, err := r.bucket.Put(privatebucket.LimitedMembersKey, data)
	if err != nil {
		r.t.Errorf("write limited-members holding %s to %v: %v", person, projects, err)
		return
	}
	for deadline := time.Now().Add(listenerWaitBound(r.t)); ; time.Sleep(10 * time.Millisecond) {
		r.view.mu.Lock()
		applied := r.view.applied >= revision
		r.view.mu.Unlock()
		if applied {
			return
		}
		if time.Now().After(deadline) {
			r.t.Errorf("the view did not apply revision %d of limited-members, which holds %s to %v", revision, person, projects)
			return
		}
	}
}

// personToken is a token the broker answers as session's, acting for the session's person
// (personOf), of project scope person and listing projects: the token an agent's own trade makes.
// On a held rig limited-members holds that person to projects.
func (r *edgeRig) personToken(session string, projects ...string) string {
	token := "access-token-of-" + session
	answer := sessionAnswer(session, personOf(session), r.caller.JKT())
	answer.Projects = slices.Sorted(slices.Values(projects))
	r.limit(answer.Person, answer.Projects)
	r.broker.Says(token, answer)
	return token
}

// namedToken is a named project's token for session: an operator's entry's, its one project. On a
// held rig limited-members holds the session's person to that project.
func (r *edgeRig) namedToken(session, project string) string {
	token := "named-token-of-" + session
	answer := sessionAnswer(session, personOf(session), r.caller.JKT())
	answer.ProjectScope = ciphertoken.ProjectScopeNamed
	answer.Projects = []string{project}
	r.limit(answer.Person, answer.Projects)
	r.broker.Says(token, answer)
	return token
}

// call sends one request through the whole stack: the credential, then the route.
func (r *edgeRig) call(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, brokerTokenRequest(t, r.caller, method, path, token, body))
	return recorder
}

// subscribe registers session under token for consumer delivery, following topics.
func (r *edgeRig) subscribe(t *testing.T, token, session string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return r.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...))
}

// placeElsewhere writes session's entry as another listener's registration under a token listing
// projects would, and its interest row, so the rig's reads find a session it did not register.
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
	var entry session.SessionEntry
	if err := json.Unmarshal(stored.Value(), &entry); err != nil {
		t.Fatalf("decode %s's session entry %s: %v", sessionID, stored.Value(), err)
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
