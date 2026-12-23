package main

// private_projects_test.go holds the private rule (private_projects.go) on a shared listener: the
// rig of a listener in no edge mode (newEdgeRigServing with no project), with real broker-token
// admission, whose copy of the private projects reads the bucket Dispatch writes on the rig's own
// bus. Each refusal row has controls beside it that the same request passes: the same project
// public, a token that names it, and a caller that presents no broker token.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	privOwner    = "ses_priv_owner"
	privIntruder = "ses_infra_intruder"
	privRole     = "legion-priv-priv-7-architect" // contracts.RoleProject: PRIV
	privTopic    = "notifications.dispatch.issue.PRIV.>"
	privShared   = "private-rule-shared-token"
)

// privateRig is a shared listener's rig whose copy of the private projects reads the rig's bus,
// held by its routes and its relays alike, as main holds one copy for both. Its routes keep a
// known-session store, so a stopped session is read and sent to as a deployed listener reads it,
// and raise their wake reports through a reporter of their own (newRigWakeReporter), which wakes
// reads.
type privateRig struct {
	*edgeRig
	private *privateProjects
	bucket  natsgo.KeyValue
	// shared is the rig's routes behind the shared bearer beside broker tokens, as a listener
	// configured with ENVOY_API_TOKEN serves them, and identity the routes behind a cluster's
	// projected identity tokens (ENVOY_OIDC_ISSUER), which issuer mints.
	shared, identity http.Handler
	issuer           clusterIssuer
	// brokers is the rig's broker-token credential, which every handler of its routes checks.
	brokers *brokerTokens
	// met holds envoy_private_frames_withheld_total, the relay's count of the frames it dropped.
	met   *metrics.Registry
	wakes *natsgo.Subscription
}

// privateRigOptions are what a row sets on the rig's copy and relays before its routes and relays
// take them: now, the copy's clock where it is not the wall clock's; unread, a copy the rig reads
// nothing into, so it holds no list until the row's own read; noBucket, a hub with no provisioned
// private-projects bucket, which the row creates (createBucket), and which implies unread; and
// nakDelay, the first wait of a frame the relay gives back, production's where
// it is zero.
type privateRigOptions struct {
	now      func() time.Time
	unread   bool
	noBucket bool
	nakDelay time.Duration
}

func newPrivateRig(t *testing.T) *privateRig {
	t.Helper()
	return newPrivateRigWith(t, privateRigOptions{})
}

func newPrivateRigWith(t *testing.T, options privateRigOptions) *privateRig {
	t.Helper()
	// The relays take the copy before they start, as main gives it to them; the copy reads the
	// rig's connection, which exists only once the rig does, and nothing reads it before p.read.
	var conn func() *natsgo.Conn
	private := newPrivateProjects(func() *natsgo.Conn { return conn() }, logging.New("test"))
	if options.now != nil {
		private.now = options.now
	}
	met := metrics.New()
	rig := newEdgeRigServing(t, nil, func(relays *sessionRelays) {
		relays.private, relays.privateWithheld = private, newPrivateWithheldCounter(met)
		if options.nakDelay > 0 {
			relays.nakDelay = options.nakDelay
		}
	})
	conn = rig.harness.client.Connection
	onStillClock(rig.deps, rig.harness.sessionClock)
	rig.deps.privateProjects = private
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	p := &privateRig{edgeRig: rig, private: private, met: met, issuer: newClusterIssuer(t),
		brokers: listenerBrokerTokens(t, rig.broker), wakes: subscribeWakes(t, rig.harness.client.Conn)}
	p.rebuildRoutes()
	if options.noBucket {
		return p
	}
	p.createBucket(t)
	if !options.unread {
		p.read(t)
	}
	return p
}

// createBucket creates the private projects' bucket on the rig's hub as Dispatch's writer leaves
// it after a pass: no project private, and the writer's completion marker
// (bus.PrivateProjectsSyncedKey) present.
func (p *privateRig) createBucket(t *testing.T) {
	t.Helper()
	p.bucket = createSyncedBucket(t, p.harness.client.JS())
}

// createSyncedBucket creates the private projects' bucket with js and puts the writer's completion
// marker in it, as a writer's finished pass does.
func createSyncedBucket(t *testing.T, js natsgo.JetStreamContext) natsgo.KeyValue {
	t.Helper()
	bucket, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
		t.Fatalf("put %s's completion marker: %v", bus.PrivateProjectsBucket, err)
	}
	return bucket
}

// rebuildRoutes registers the rig's routes again over its deps and puts each credential's handler
// in front of them, as main registers them once the copy and the known-session store exist: the
// session list and the interest routes take both when they are built, so a row that changes either
// rebuilds them.
func (p *privateRig) rebuildRoutes() {
	logger := p.harness.config.logger
	p.mux = http.NewServeMux()
	registerV1Routes(p.mux, p.deps, "test-machine", logger)
	p.handler = apiAuth(listenerAPIAuth{brokers: p.brokers, logger: logger}, p.mux)
	p.shared = apiAuth(listenerAPIAuth{token: privShared, brokers: p.brokers, logger: logger}, p.mux)
	p.identity = apiAuth(listenerAPIAuth{verifier: p.issuer.verifier, brokers: p.brokers, logger: logger}, p.mux)
}

// withheld is envoy_private_frames_withheld_total{reason=...} as the listener's /metrics renders
// it, -1 for no series.
func (p *privateRig) withheld(t *testing.T, reason string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	p.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return counterValue(t, recorder.Body.String(), `envoy_private_frames_withheld_total{reason="`+reason+`"}`)
}

// makePrivate writes project's key as Dispatch does while the project is private, and has the
// copy read it.
func (p *privateRig) makePrivate(t *testing.T, project string) {
	t.Helper()
	if _, err := p.bucket.Put(project, []byte("private")); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	p.read(t)
	if projects, _ := p.private.current(); !slices.Contains(projects, project) {
		t.Fatalf("the copy reads %v after %s was made private", projects, project)
	}
}

// makePublic deletes project's key as Dispatch does once the project is public, and has the copy
// read it.
func (p *privateRig) makePublic(t *testing.T, project string) {
	t.Helper()
	if err := p.bucket.Delete(project); err != nil {
		t.Fatalf("make %s public: %v", project, err)
	}
	p.read(t)
	if projects, _ := p.private.current(); slices.Contains(projects, project) {
		t.Fatalf("the copy reads %v after %s was made public", projects, project)
	}
}

// read runs one pass of the copy and requires a list it may act on.
func (p *privateRig) read(t *testing.T) {
	t.Helper()
	p.private.refresh(t.Context())
	if _, ok := p.private.current(); !ok {
		t.Fatal("the copy of the private projects holds no list it may act on after a read")
	}
}

// services are the credentials that present no broker token, each as a function sending one
// request on it: the shared bearer, a cluster's projected identity token, and open loopback, a
// request with no credential to a listener that requires none.
func (p *privateRig) services(t *testing.T) map[string]func(method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	send := func(handler http.Handler, authorization string) func(method, path, body string) *httptest.ResponseRecorder {
		return func(method, path, body string) *httptest.ResponseRecorder {
			t.Helper()
			request := httptest.NewRequest(method, path, strings.NewReader(body))
			request.Host = "127.0.0.1:9020"
			if body != "" {
				request.Header.Set("Content-Type", "application/json")
			}
			if authorization != "" {
				request.Header.Set("Authorization", authorization)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			return recorder
		}
	}
	return map[string]func(method, path, body string) *httptest.ResponseRecorder{
		"the shared bearer": send(p.shared, "Bearer "+privShared),
		"an identity token": send(p.identity, "Bearer "+p.issuer.token(t, listenerTestSubject)),
		"open loopback":     send(p.handler, ""),
	}
}

// callShared sends one request on the shared bearer, a service credential.
func (p *privateRig) callShared(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+privShared)
	recorder := httptest.NewRecorder()
	p.shared.ServeHTTP(recorder, request)
	return recorder
}

// claimAs claims role for session as a hard claim, last claim wins.
func (p *privateRig) claimAs(t *testing.T, token, session, role string) *httptest.ResponseRecorder {
	t.Helper()
	return p.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, session, role))
}

// sendTo sends one direct message from the INFRA session to target, under token.
func (p *privateRig) sendTo(t *testing.T, token, target string) *httptest.ResponseRecorder {
	t.Helper()
	return p.call(t, http.MethodPost, token, "/v1/messages/send",
		fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's session"}`, target, privIntruder))
}

// listed is GET /v1/sessions as recorder answered it, by session id.
func listed(t *testing.T, recorder *httptest.ResponseRecorder) map[string]listenerwire.SessionInfo {
	t.Helper()
	requireStatus(t, recorder, http.StatusOK, "GET /v1/sessions")
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET /v1/sessions %s: %v", recorder.Body.String(), err)
	}
	byID := map[string]listenerwire.SessionInfo{}
	for _, row := range rows {
		byID[row.SessionID] = row
	}
	return byID
}

// serviceSession registers a session on the shared bearer, which follows PRIV's issues and claims
// PRIV's role: a service session, which the rule does not hold, but whose row shows PRIV's role and
// topic to every reader.
func (p *privateRig) serviceSession(t *testing.T, sessionID string) {
	t.Helper()
	requireStatus(t, p.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", privTopic)), http.StatusOK, "the service session's registration")
	requireStatus(t, p.callShared(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, privRole)), http.StatusOK, "the service session's claim")
}

// holder is the session the claim of role names.
func (p *privateRig) holder(t *testing.T, role string) string {
	t.Helper()
	held, err := p.deps.registry.RoleClaim(t.Context(), role)
	if err != nil {
		t.Fatalf("read the claim of %s: %v", role, err)
	}
	return held.HolderSessionID
}

// ownedPrivRole registers PRIV's own session and has it hold privRole, and registers the INFRA
// session; it returns the two tokens.
func (p *privateRig) ownedPrivRole(t *testing.T) (owner, intruder string) {
	t.Helper()
	owner, intruder = p.namedToken(privOwner, "PRIV"), p.namedToken(privIntruder, "INFRA")
	requireStatus(t, p.subscribe(t, owner, privOwner), http.StatusOK, "the PRIV session's registration")
	requireStatus(t, p.subscribe(t, intruder, privIntruder), http.StatusOK, "the INFRA session's registration")
	requireStatus(t, p.call(t, http.MethodPost, owner, "/v1/roles/set",
		fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, privOwner, privRole)), http.StatusOK, "PRIV's claim of its own role")
	return owner, intruder
}

// A session whose token names only INFRA claims and reads PRIV's Legion role on a shared
// listener. While PRIV is private both are refused 403 role_not_in_project, and the claim still
// names PRIV's own session; in either form of the role's name. The controls read and claim the
// same role: PRIV public, a token naming PRIV, and each service credential claiming for the INFRA
// session.
func TestAPrivateProjectsRoleIsNeitherClaimedNorReadByATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		_, intruder := rig.ownedPrivRole(t)
		rig.makePrivate(t, "PRIV")
		for _, name := range []string{privRole, "PRIV." + privRole} {
			claim := rig.claimAs(t, intruder, privIntruder, name)
			t.Logf("POST /v1/roles/set as the INFRA session, role %s: %d %s", name, claim.Code, strings.TrimSpace(claim.Body.String()))
			requireEdgeRefusal(t, claim, http.StatusForbidden, edgeRoleNotInProject, "the INFRA session's claim of "+name)
			read := rig.call(t, http.MethodGet, intruder, "/v1/roles/"+name, "")
			t.Logf("GET /v1/roles/%s as the INFRA session: %d %s", name, read.Code, strings.TrimSpace(read.Body.String()))
			requireEdgeRefusal(t, read, http.StatusForbidden, edgeRoleNotInProject, "the INFRA session's read of "+name)
		}
		if holder := rig.holder(t, privRole); holder != privOwner {
			t.Errorf("the claim of %s names %q, want PRIV's own session %s", privRole, holder, privOwner)
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		_, intruder := rig.ownedPrivRole(t)
		requireStatus(t, rig.call(t, http.MethodGet, intruder, "/v1/roles/"+privRole, ""), http.StatusOK, "the INFRA session's read of a public project's role")
		requireStatus(t, rig.claimAs(t, intruder, privIntruder, privRole), http.StatusOK, "the INFRA session's claim of a public project's role")
		if holder := rig.holder(t, privRole); holder != privIntruder {
			t.Errorf("the claim of %s names %q, want %s, whose claim of a public project's role lands as before", privRole, holder, privIntruder)
		}
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.ownedPrivRole(t)
		rig.makePrivate(t, "PRIV")
		const peer = "ses_priv_peer"
		token := rig.personToken(peer, "INFRA", "PRIV")
		requireStatus(t, rig.subscribe(t, token, peer), http.StatusOK, "the registration of a session whose token names PRIV")
		requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+privRole, ""), http.StatusOK, "the read of PRIV's role by a token that names PRIV")
		requireStatus(t, rig.claimAs(t, token, peer, privRole), http.StatusOK, "the claim of PRIV's role by a token that names PRIV")
	})
	t.Run("service credentials (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.ownedPrivRole(t)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			requireStatus(t, call(http.MethodGet, "/v1/roles/"+privRole, ""), http.StatusOK, "a read on "+name)
			claim := call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, privIntruder, privRole))
			requireStatus(t, claim, http.StatusOK, "a claim on "+name+", a service credential the rule does not hold")
		}
	})
}

// A session whose token names only INFRA registers PRIV's issue events, by name and through a
// wildcard that reaches them. While PRIV is private the registration is 403 topic_not_in_project
// naming exactly those two topics; its topics of INFRA, of a public project, of GitHub and of no
// project register, and the same registration passes while PRIV is public, for a token that names
// PRIV and on each service credential.
func TestATopicOfAPrivateProjectIsNotFollowedByATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const wildcard = "notifications.dispatch.issue.>"
	topics := []string{privTopic, wildcard, "notifications.dispatch.issue.INFRA.>", "notifications.dispatch.issue.PUB.>",
		"notifications.github.acme.widgets.>", "notifications.team.example-team"}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.makePrivate(t, "PRIV")
		token := rig.namedToken(privIntruder, "INFRA")
		registration := rig.subscribe(t, token, privIntruder, topics...)
		t.Logf("subscribe %v as the INFRA session: %d %s", topics, registration.Code, strings.TrimSpace(registration.Body.String()))
		requireTopicRefusal(t, registration, edgeTopicNotInProject, privTopic, wildcard)
		requireStatus(t, rig.subscribe(t, token, privIntruder, topics[2:]...), http.StatusOK, "the registration of the topics the refusal did not name")
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, topics...), http.StatusOK, "the registration while PRIV is public")
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.makePrivate(t, "PRIV")
		requireStatus(t, rig.subscribe(t, rig.personToken(privIntruder, "INFRA", "PRIV"), privIntruder, topics...), http.StatusOK, "the registration by a token naming PRIV")
	})
	t.Run("service credentials (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			session := "ses_service_" + strings.ReplaceAll(name, " ", "_")
			requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...)), http.StatusOK, "the registration on "+name)
		}
	})
}

// A session whose token names only INFRA publishes to PRIV's role lane, in either form. While PRIV
// is private the publish is 403 topic_not_in_project and nothing reaches the holder: the first
// frame it receives is a marker published after the refusals. The controls' publishes reach PRIV's
// holder: PRIV public, a token naming PRIV, and each service credential.
func TestAPublishToAPrivateProjectsRoleLaneIsRefusedToATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	lanes := []string{contracts.RoleSubject("PRIV", privRole), contracts.RoleTopicPrefix + privRole}
	body := func(topic string) string {
		return fmt.Sprintf(`{"topic":%q,"message":"for PRIV's architect","source":"agent","source_session":%q}`, topic, privIntruder)
	}
	publish := func(rig *privateRig, token, topic string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, token, "/v1/messages/publish", body(topic))
	}
	// reaches requires answer to be a publish PRIV's holder, standIn, receives next.
	reaches := func(t *testing.T, standIn *sessionStandIn, answer *httptest.ResponseRecorder, asked string) {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, asked)
		var published listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil {
			t.Fatalf("decode the answer of %s %s: %v", asked, answer.Body.String(), err)
		}
		if frames := receiveFrames(t, standIn, 1); frames[0].item.EventID != published.EventID {
			t.Errorf("PRIV's holder received %s, want %s's %s", frames[0].item.EventID, asked, published.EventID)
		}
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		_, intruder := rig.ownedPrivRole(t)
		standIn := startSessionStandIn(t, rig.url, privOwner, answerDone)
		rig.makePrivate(t, "PRIV")
		for _, lane := range lanes {
			answer := publish(rig, intruder, lane)
			t.Logf("publish to %s as the INFRA session: %d %s", lane, answer.Code, strings.TrimSpace(answer.Body.String()))
			requireEdgeRefusal(t, answer, http.StatusForbidden, edgeTopicNotInProject, "the INFRA session's publish to "+lane)
		}
		reaches(t, standIn, rig.callShared(t, http.MethodPost, "/v1/messages/publish", body(lanes[0])), "the marker publish on the shared bearer")
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.ownedPrivRole(t)
		standIn := startSessionStandIn(t, rig.url, privOwner, answerDone)
		rig.makePrivate(t, "PRIV")
		token := rig.personToken(privIntruder, "INFRA", "PRIV")
		requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the registration of a session whose token names PRIV")
		for _, lane := range lanes {
			reaches(t, standIn, publish(rig, token, lane), "the publish to "+lane+" by a token naming PRIV")
		}
	})
	t.Run("service credentials (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.ownedPrivRole(t)
		standIn := startSessionStandIn(t, rig.url, privOwner, answerDone)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			reaches(t, standIn, call(http.MethodPost, "/v1/messages/publish", body(lanes[0])), "the publish on "+name)
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		_, intruder := rig.ownedPrivRole(t)
		standIn := startSessionStandIn(t, rig.url, privOwner, answerDone)
		answer := publish(rig, intruder, lanes[0])
		requireStatus(t, answer, http.StatusOK, "the INFRA session's publish to a public project's role lane")
		var published listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil {
			t.Fatalf("decode the publish answer %s: %v", answer.Body.String(), err)
		}
		if frames := receiveFrames(t, standIn, 1); frames[0].item.EventID != published.EventID {
			t.Errorf("PRIV's holder received %s, want the publish %s", frames[0].item.EventID, published.EventID)
		}
	})
}

// A session whose token names only INFRA took PRIV's role and followed PRIV's issue events while
// PRIV was public. Once PRIV is private, its next registration, a heartbeat naming neither,
// releases the claim and drops the stored topic, each named in the answer's warnings.
func TestARegistrationReleasesTheRoleAndDropsTheTopicsOfAProjectMadePrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	token := rig.namedToken(privIntruder, "INFRA")
	requireStatus(t, rig.subscribe(t, token, privIntruder, privTopic), http.StatusOK, "the INFRA session's registration while PRIV is public")
	requireStatus(t, rig.claimAs(t, token, privIntruder, privRole), http.StatusOK, "the INFRA session's claim while PRIV is public")
	rig.makePrivate(t, "PRIV")

	heartbeat := rig.subscribe(t, token, privIntruder)
	requireStatus(t, heartbeat, http.StatusOK, "the INFRA session's heartbeat once PRIV is private")
	var answer struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(heartbeat.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the heartbeat's answer %s: %v", heartbeat.Body.String(), err)
	}
	t.Logf("the heartbeat's warnings: %q", answer.Warnings)
	for _, named := range []string{"role " + privRole + " was released", privTopic + " was removed"} {
		if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.HasPrefix(warning, named) }) {
			t.Errorf("the heartbeat's warnings %q name nothing beginning %q", answer.Warnings, named)
		}
	}
	if holder := rig.holder(t, privRole); holder == privIntruder {
		t.Errorf("the claim of %s still names %s once PRIV is private", privRole, privIntruder)
	}
	row, err := rig.deps.registry.Get(t.Context(), privIntruder)
	if err != nil {
		t.Fatalf("read the INFRA session's interest row: %v", err)
	}
	if slices.Contains(row.Topics, privTopic) {
		t.Errorf("the INFRA session's row still follows %s once PRIV is private: %v", privTopic, row.Topics)
	}
}

// While the copy holds no list it may act on - none read yet, or the last one older than its
// stale bound - every act for a project the token does not name is 503
// private_projects_unknown with Retry-After: the lists of sessions and of interests among them,
// which never answer short of a row because the listener cannot tell whether to show it. An act
// for the token's own project or for no project is served, and so is every request a service
// credential makes.
func TestTheListenerActsForNoUnnamedProjectWhileItCannotReadThePrivateProjects(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	for _, row := range []struct {
		name    string
		options privateRigOptions
		blind   func()
	}{
		{"before the first read", privateRigOptions{unread: true}, func() {}},
		{"past the stale bound", privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }}, func() {
			offset.Store(int64(privateProjectsStale + time.Minute))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPrivateRigWith(t, row.options)
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the INFRA session's registration")
			rig.placeElsewhere(t, privOwner, "PRIV")
			row.blind()
			t.Cleanup(func() { offset.Store(0) })
			for name, answer := range map[string]*httptest.ResponseRecorder{
				"a claim of PRIV's role":               rig.claimAs(t, token, privIntruder, privRole),
				"a read of PRIV's role":                rig.call(t, http.MethodGet, token, "/v1/roles/"+privRole, ""),
				"a registration of PRIV's topic":       rig.subscribe(t, token, privIntruder, privTopic),
				"a read of PRIV's session":             rig.call(t, http.MethodGet, token, "/v1/registry/"+privOwner, ""),
				"a read of PRIV's session's interests": rig.call(t, http.MethodGet, token, "/v1/interests/"+privOwner, ""),
				"the list of sessions":                 rig.call(t, http.MethodGet, token, "/v1/sessions", ""),
				"the list of interests":                rig.call(t, http.MethodGet, token, "/v1/interests/", ""),
				"a send to PRIV's session":             rig.sendTo(t, token, privOwner),
			} {
				requireEdgeRefusal(t, answer, http.StatusServiceUnavailable, privateProjectsUnknown, name)
				if answer.Header().Get("Retry-After") != "1" {
					t.Errorf("%s: Retry-After %q, want 1", name, answer.Header().Get("Retry-After"))
				}
			}
			requireStatus(t, rig.claimAs(t, token, privIntruder, "legion-infra-infra-3-architect"), http.StatusOK, "a claim of INFRA's own role")
			requireStatus(t, rig.claimAs(t, token, privIntruder, "lead-reviewer"), http.StatusOK, "a claim of a role of no project")
			requireStatus(t, rig.subscribe(t, token, privIntruder, "notifications.dispatch.issue.INFRA.>"), http.StatusOK, "a registration of INFRA's own topic")
			for name, call := range rig.services(t) {
				for _, path := range []string{"/v1/sessions", "/v1/interests/", "/v1/registry/" + privOwner, "/v1/roles/" + privRole} {
					if answer := call(http.MethodGet, path, ""); answer.Code == http.StatusServiceUnavailable {
						t.Errorf("%s: GET %s answered %d %s, want an answer that needs no list", name, path, answer.Code, answer.Body.String())
					}
				}
			}
		})
	}
}

func TestPrivateRegistrationOutageRenewsOnlyTheRecordedBrokerCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		broker   bool
		recorded bool
		want     int64
	}{
		{name: "recorded broker", broker: true, recorded: true, want: 1},
		{name: "recorded non-broker", recorded: true},
		{name: "broker mark without a recorded credential", broker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{unread: true})
			rig.deps.checkCounters = newProductionCheckCounters(rig.met)
			const id = privIntruder
			stamp := rig.harness.sessionClock.Now().Add(-time.Second).UnixMilli()
			credentialAt := int64(0)
			if tc.recorded {
				credentialAt = stamp
			}
			rawPut(t, rig, bus.SessionBucket, id, map[string]any{
				"session_id": id, "machine_id": "test-machine", "updated_at": stamp,
				"projects": []string{"INFRA"}, "broker_token": tc.broker, "credential_at": credentialAt,
			})
			before := leaderEntry(t, rig, id)
			if before.UpdatedAt != stamp || before.BrokerToken != tc.broker || before.CredentialRecorded() != tc.recorded {
				t.Fatalf("fixture did not store the selected credential: %+v", before)
			}
			answer := rig.subscribe(t, rig.namedToken(id, "INFRA"), id, privTopic)
			requireEdgeRefusal(t, answer, http.StatusServiceUnavailable, privateProjectsUnknown, "registration during the outage")
			if got := termCounter(t, rig.met, "envoy_listener_record_writes_total", `{term="private_outage_renewal"}`); got != tc.want {
				t.Errorf("private outage renewal sends = %d, want %d", got, tc.want)
			}
			if got := termCounter(t, rig.met, "envoy_edge_session_writes_total", `{kind="renewal"}`); got != 0 {
				t.Errorf("shared outage counted %d edge writes, want none", got)
			}
			after := leaderEntry(t, rig, id)
			if tc.want == 1 {
				if after.UpdatedAt <= before.UpdatedAt || !after.BrokerToken || !after.CredentialRecorded() || !slices.Equal(after.Projects, before.Projects) {
					t.Errorf("renewal did not advance the heartbeat with the same broker credential: before %+v; after %+v", before, after)
				}
			} else if after.UpdatedAt != before.UpdatedAt {
				t.Errorf("outage advanced an ineligible heartbeat from %d to %d", before.UpdatedAt, after.UpdatedAt)
			}
		})
	}
}

// A session whose token names only INFRA reads the session list and PRIV's own session's registry
// entry, in both views. While PRIV is private, PRIV's session is no row of the list and its entry
// is the 404 of a session no listener has heard of, word for word, so it names no title, role,
// topic or last registration; a service session that holds PRIV's role and follows PRIV's issues
// is a row with neither. The controls read the same: PRIV public, a token naming PRIV, and the
// shared bearer, each of which sees PRIV's session, role and topic.
func TestAPrivateProjectsSessionsRolesAndTopicsAreHiddenFromATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const service = "ses_service_for_priv"
	reads := func(rig *privateRig, read func(path string) *httptest.ResponseRecorder) (sessions map[string]listenerwire.SessionInfo, entry, registration int) {
		return listed(t, read("/v1/sessions")), read("/v1/registry/" + privOwner).Code, read("/v1/registry/" + privOwner + "?view=registration").Code
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		_, intruder := rig.ownedPrivRole(t)
		rig.makePrivate(t, "PRIV")
		rig.serviceSession(t, service)
		rows, entry, registration := reads(rig, func(path string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodGet, intruder, path, "")
		})
		if _, shown := rows[privOwner]; shown {
			t.Errorf("the INFRA token's session list shows PRIV's session %s", privOwner)
		}
		if entry != http.StatusNotFound || registration != http.StatusNotFound {
			t.Errorf("the INFRA token's reads of PRIV's session answer %d and %d, want 404 and 404", entry, registration)
		}
		for _, view := range []string{"", "?view=registration"} {
			hidden := rig.call(t, http.MethodGet, intruder, "/v1/registry/"+privOwner+view, "")
			never := rig.call(t, http.MethodGet, intruder, "/v1/registry/ses_no_such_session"+view, "")
			if want := strings.ReplaceAll(never.Body.String(), "ses_no_such_session", privOwner); hidden.Body.String() != want {
				t.Errorf("GET /v1/registry/%s%s answers %s, want the answer of a session no listener has heard of, %s", privOwner, view, hidden.Body.String(), want)
			}
		}
		row, shown := rows[service]
		if !shown || slices.Contains(row.Roles, privRole) || slices.Contains(row.Topics, privTopic) {
			t.Errorf("the INFRA token's list shows the service session as %+v (shown %t), want it without PRIV's role and topic", row, shown)
		}
		read := rig.call(t, http.MethodGet, intruder, "/v1/registry/"+service, "")
		var info listenerwire.SessionInfo
		if err := json.Unmarshal(read.Body.Bytes(), &info); err != nil || read.Code != http.StatusOK || slices.Contains(info.Roles, privRole) || slices.Contains(info.Topics, privTopic) {
			t.Errorf("the INFRA token's read of the service session answers %d %s, want 200 without PRIV's role and topic", read.Code, read.Body.String())
		}
	})
	for _, control := range []struct {
		name    string
		private bool
		read    func(rig *privateRig, path string) *httptest.ResponseRecorder
	}{
		{"public (control)", false, func(rig *privateRig, path string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), path, "")
		}},
		{"a token naming the project (control)", true, func(rig *privateRig, path string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodGet, rig.personToken("ses_priv_reader", "INFRA", "PRIV"), path, "")
		}},
		{"the shared bearer (control)", true, func(rig *privateRig, path string) *httptest.ResponseRecorder {
			return rig.callShared(t, http.MethodGet, path, "")
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.ownedPrivRole(t)
			if control.private {
				rig.makePrivate(t, "PRIV")
			}
			rig.serviceSession(t, service)
			rows, entry, registration := reads(rig, func(path string) *httptest.ResponseRecorder { return control.read(rig, path) })
			if _, shown := rows[privOwner]; !shown || entry != http.StatusOK || registration != http.StatusOK {
				t.Errorf("PRIV's session: listed %t, entry %d, registration %d, want listed, 200 and 200", shown, entry, registration)
			}
			if row := rows[service]; !slices.Contains(row.Roles, privRole) || !slices.Contains(row.Topics, privTopic) {
				t.Errorf("the service session's row is %+v, want PRIV's role and topic", row)
			}
		})
	}
}

// A session whose token names only INFRA sends a direct message to PRIV's session. While PRIV is
// private the send is the 404 of a session no listener has heard of, and nothing reaches PRIV's
// session: the first frame it receives is a marker the shared bearer sends after the refusal. The
// controls' sends reach it: PRIV public, a token naming PRIV, and each service credential.
func TestASendToAPrivateProjectsSessionIsRefusedToATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	message := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's session"}`, privOwner, privIntruder)
	// reaches requires answer to be a send PRIV's session, standIn, receives next.
	reaches := func(t *testing.T, standIn *sessionStandIn, answer *httptest.ResponseRecorder, asked string) {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, asked)
		var sent struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil || sent.EventID == "" {
			t.Fatalf("decode the event id of %s from %s: %v", asked, answer.Body.String(), err)
		}
		if frames := receiveFrames(t, standIn, 1); frames[0].item.EventID != sent.EventID {
			t.Errorf("PRIV's session received %s, want %s's %s", frames[0].item.EventID, asked, sent.EventID)
		}
	}
	setUp := func(t *testing.T, private bool) (*privateRig, *sessionStandIn) {
		t.Helper()
		rig := newPrivateRig(t)
		rig.ownedPrivRole(t)
		standIn := startSessionStandIn(t, rig.url, privOwner, answerDone)
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig, standIn
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig, standIn := setUp(t, true)
		answer := rig.sendTo(t, rig.namedToken(privIntruder, "INFRA"), privOwner)
		t.Logf("send to %s: %d %s", privOwner, answer.Code, strings.TrimSpace(answer.Body.String()))
		requireStatus(t, answer, http.StatusNotFound, "the INFRA token's send to PRIV's session")
		if want := unknownSession(privOwner); !strings.Contains(answer.Body.String(), want.Error) {
			t.Errorf("the refused send answers %s, want the answer of a session no listener has heard of", answer.Body.String())
		}
		reaches(t, standIn, rig.callShared(t, http.MethodPost, sendRoute, message), "the marker send on the shared bearer")
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig, standIn := setUp(t, false)
		reaches(t, standIn, rig.sendTo(t, rig.namedToken(privIntruder, "INFRA"), privOwner), "the INFRA token's send while PRIV is public")
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig, standIn := setUp(t, true)
		reaches(t, standIn, rig.sendTo(t, rig.personToken(privIntruder, "INFRA", "PRIV"), privOwner), "the send by a token naming PRIV")
	})
	t.Run("service credentials (control)", func(t *testing.T) {
		t.Parallel()
		rig, standIn := setUp(t, true)
		for name, call := range rig.services(t) {
			reaches(t, standIn, call(http.MethodPost, sendRoute, message), "the send on "+name)
		}
	})
}

// Before the first synced listing, a missing or unfinished bucket reads as no project private,
// while a refused read is unknown. A synced listing gives its keys. A static user reads no bucket.
func TestWhatTheCopyReadsFromEachBucketAHubCanHold(t *testing.T) {
	t.Parallel()
	writerSeed, writerPublic := testnats.User(t)
	staticSeed, staticPublic := testnats.User(t)
	calloutSeed, calloutPublic := testnats.User(t)
	static := natsgrant.Listener("private-reader")
	callout := natsgrant.Listener("private-reader")
	callout.Publish = append(callout.Publish, natsgrant.PrivateProjectsRead()...)
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: writerPublic, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: staticPublic, Publish: static.Publish, Subscribe: static.Subscribe},
		testnats.StaticUser{NKey: calloutPublic, Publish: callout.Publish, Subscribe: callout.Subscribe},
	), []string{"-js"}, false)
	// Each reader connects through the bus, as the listener's client does: the bus names a publish
	// the server's grant refuses (bus.ErrPublishDenied) only on a connection a client owns.
	connect := func(seed string) *natsgo.Conn {
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(func(key string) (string, bool) {
			if key == bus.NkeySeedEnvVar {
				return seed, true
			}
			return "", false
		}))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client.Connection()
	}
	read := func(conn *natsgo.Conn, static bool) ([]string, bool) {
		t.Helper()
		private := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
		private.static = static
		private.refresh(t.Context())
		return private.current()
	}
	writer := connect(writerSeed)
	if projects, ok := read(writer, false); !ok || len(projects) != 0 {
		t.Errorf("a bucket no program created reads as private projects %v (a list: %t), want none private", projects, ok)
	}
	js, err := writer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	if projects, ok := read(writer, false); !ok || len(projects) != 0 {
		t.Errorf("an unfinished bucket reads as private projects %v (a list: %t), want none private", projects, ok)
	}
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if projects, ok := read(connect(calloutSeed), false); !ok || !slices.Equal(projects, []string{"PRIV"}) {
		t.Errorf("the auth service's listener grant reads private projects %v (a list: %t), want [PRIV]", projects, ok)
	}
	if projects, ok := read(connect(staticSeed), false); ok {
		t.Errorf("a grant that refuses the read gives a list it may act on, %v, want none", projects)
	}
	if projects, ok := read(connect(staticSeed), true); !ok || len(projects) != 0 {
		t.Errorf("a static listener user's copy reads private projects %v (a list: %t), want none private", projects, ok)
	}
	if err := bucket.Delete("PRIV"); err != nil {
		t.Fatal(err)
	}
	if projects, ok := read(writer, false); !ok || len(projects) != 0 {
		t.Errorf("the bucket whose one key was deleted reads as private projects %v (a list: %t), want none private", projects, ok)
	}
}

// Before a synced listing, both an absent bucket and an empty bucket allow a cross-project claim
// and report absent. After a synced listing, a missing or unsynced bucket refuses the claim.
func TestAColdListenerActsAsBeforeUntilTheFirstSyncedListing(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{noBucket: true})
	logs := &logtest.Buffer{}
	rig.private.logger = logging.NewWithWriter("test", logs)
	requireGauges := func(what string, absent, unknown int64) {
		t.Helper()
		if got := rig.private.absent(); got != absent {
			t.Errorf("%s: envoy_private_projects_absent reads %d, want %d", what, got, absent)
		}
		if got := rig.private.unknown(); got != unknown {
			t.Errorf("%s: envoy_private_projects_unknown reads %d, want %d", what, got, unknown)
		}
	}
	requireUnknown := func(answer *httptest.ResponseRecorder, what string) {
		t.Helper()
		requireStatus(t, answer, http.StatusServiceUnavailable, what)
		if !strings.Contains(answer.Body.String(), privateProjectsUnknown) || answer.Header().Get("Retry-After") != "1" {
			t.Errorf("%s answered %s (Retry-After %q), want private_projects_unknown, Retry-After 1", what, answer.Body.String(), answer.Header().Get("Retry-After"))
		}
	}
	rig.private.refresh(t.Context())
	rig.private.refresh(t.Context())
	if projects, ok := rig.private.current(); !ok || len(projects) != 0 {
		t.Fatalf("the copy over an absent bucket holds %v (a list it may act on: %t), want no project private", projects, ok)
	}
	requireGauges("an absent bucket", 1, 0)
	if got := strings.Count(logs.String(), privateProjectsAbsentLine); got != 1 {
		t.Errorf("two reads of an absent bucket logged %q %d times, want once:\n%s", privateProjectsAbsentLine, got, logs.String())
	}
	const claimant, service = "ses_cold_claimant", "ses_cold_service"
	token := rig.namedToken(claimant, "INFRA")
	requireStatus(t, rig.subscribe(t, token, claimant), http.StatusOK, "the claimant's registration")
	requireStatus(t, rig.claimAs(t, token, claimant, "legion-pub-pub-1-architect"), http.StatusOK, "the INFRA token's claim of a PUB role over an absent bucket")
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(service, "epoch-1")), http.StatusOK, "the service's registration")
	// The provisioner has created the bucket, but the writer has not put its completion marker.
	if _, err := rig.harness.client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	rig.private.refresh(t.Context())
	if projects, ok := rig.private.current(); !ok || len(projects) != 0 {
		t.Errorf("the copy over an unsynced bucket holds %v (a list it may act on: %t), want no project private", projects, ok)
	}
	requireGauges("a bucket with no completion marker", 1, 0)
	requireStatus(t, rig.claimAs(t, token, claimant, "legion-pub-pub-2-architect"), http.StatusOK, "the INFRA token's claim of a PUB role over an unfinished bucket")
	requireStatus(t, rig.claimAs(t, token, claimant, "legion-infra-infra-1-architect"), http.StatusOK, "control: the INFRA token's claim of INFRA's role")
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, service, "legion-pub-pub-3-architect")), http.StatusOK, "control: the shared bearer's claim of a PUB role")
	// A bucket removed before the first synced listing is still absent.
	if err := rig.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatalf("delete %s: %v", bus.PrivateProjectsBucket, err)
	}
	rig.private.refresh(t.Context())
	requireGauges("a bucket deleted before a synced listing", 1, 0)
	requireStatus(t, rig.claimAs(t, token, claimant, "legion-pub-pub-4-architect"), http.StatusOK, "the INFRA token's claim over a bucket deleted before a synced listing")
	createSyncedBucket(t, rig.harness.client.JS())
	rig.read(t)
	requireGauges("a finished bucket", 0, 0)
	if projects, _ := rig.private.current(); len(projects) != 0 {
		t.Errorf("the copy reads private projects %v, want none: the completion marker is no project", projects)
	}
	requireStatus(t, rig.claimAs(t, token, claimant, "legion-pub-pub-5-architect"), http.StatusOK, "the INFRA token's claim of a PUB role once the bucket is finished")
	bucket, err := rig.harness.client.JS().KeyValue(bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(bus.PrivateProjectsSyncedKey); err != nil {
		t.Fatal(err)
	}
	rig.private.refresh(t.Context())
	requireGauges("an unsynced bucket after a synced listing", 0, 1)
	requireUnknown(rig.claimAs(t, token, claimant, "legion-pub-pub-6-architect"), "a claim after the completion marker disappears")
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("synced")); err != nil {
		t.Fatal(err)
	}
	rig.read(t)
	if err := rig.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	rig.private.refresh(t.Context())
	requireGauges("a missing bucket after a synced listing", 0, 1)
	requireUnknown(rig.claimAs(t, token, claimant, "legion-pub-pub-7-architect"), "a claim after the synced bucket disappears")
}

// A subject-filtered purge removes the marker without advancing LastSeq. A listener that has
// enforced the list must stop using it and refuse a cross-project act until a new synced list.
func TestAPurgedCompletionMarkerMakesThePrivateProjectsUnknown(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	_, intruder := rig.ownedPrivRole(t)
	rig.makePrivate(t, "PRIV")
	requireEdgeRefusal(t, rig.claimAs(t, intruder, privIntruder, privRole), http.StatusForbidden, edgeRoleNotInProject, "control: PRIV is enforced")

	js := rig.harness.client.JS()
	const stream = "KV_envoy_private_projects"
	before, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Subject: "$KV.envoy_private_projects.synced"}); err != nil {
		t.Fatal(err)
	}
	after, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Created.Equal(after.Created) || before.State.LastSeq != after.State.LastSeq || before.State.Msgs != 2 || after.State.Msgs != 1 {
		t.Fatalf("purge control: before created=%v state=%+v; after created=%v state=%+v", before.Created, before.State, after.Created, after.State)
	}
	rig.private.refresh(t.Context())
	if projects, ok := rig.private.current(); ok {
		t.Errorf("the copy kept a list after the marker was purged: %v", projects)
	}
	if got := rig.private.unknown(); got != 1 {
		t.Errorf("envoy_private_projects_unknown = %d after the purge, want 1", got)
	}
	answer := rig.claimAs(t, intruder, privIntruder, privRole)
	requireStatus(t, answer, http.StatusServiceUnavailable, "a claim after the marker is purged")
	if !strings.Contains(answer.Body.String(), privateProjectsUnknown) {
		t.Errorf("claim after purge answered %s, want private_projects_unknown", answer.Body.String())
	}
}

// The wildcard rule: a topic reaches a project's subjects where its project token is the project
// or a wildcard, in each family whose names carry a project, and in each one's failed-delivery
// reports.
func TestReachesProjectReadsEachFamilyAProjectIsNamedIn(t *testing.T) {
	t.Parallel()
	for topic, want := range map[string]bool{
		"notifications.>":                                                     true,
		"notifications.dispatch.>":                                            true,
		"notifications.dispatch.issue.>":                                      true,
		"notifications.dispatch.issue.*.*.comment.created":                    true,
		"notifications.dispatch.issue.*.comment.created":                      true,
		"notifications.dispatch.document.*.>":                                 true,
		"notifications.dispatch.project.>":                                    true,
		"notifications.role.*":                                                true,
		"notifications.role.*.>":                                              true,
		"notifications.legion.*.controller":                                   true,
		"notifications.dispatch.issue.INFRA.>":                                false,
		"notifications.dispatch.issue.*.INFRA-3.>":                            true,
		"notifications.github.>":                                              false,
		"notifications.slack.>":                                               false,
		"notifications.team.*":                                                false,
		"notifications.dispatch.server.>":                                     false,
		"notifications.legion.infra.controller":                               false,
		"notifications.role.INFRA.legion-infra-infra-1-dev":                   false,
		"notifications.envoy.exceptions.>":                                    true,
		"notifications.envoy.exceptions.notifications.role.*":                 true,
		"notifications.envoy.exceptions.notifications.dispatch.issue.INFRA.>": false,
	} {
		if got := reachesProject(topic, "PRIV"); got != want {
			t.Errorf("reachesProject(%q, PRIV) = %v, want %v", topic, got, want)
		}
	}
}

// The topic rule of a token naming INFRA while PRIV is private: a topic naming PRIV in any form, a
// wildcard reaching PRIV's subjects, a Legion role of PRIV's named under INFRA's key, and a
// failed-delivery report of a PRIV subject are refused; INFRA's topics and their reports, an issue
// key of INFRA behind a wildcard project, GitHub, no project's topics, the session's own agent
// subject and every other agent subject are not, the last being the private-stream-subject rule's
// to refuse.
func TestThePrivateTopicRuleOfATokenNamingINFRA(t *testing.T) {
	t.Parallel()
	private := newPrivateProjects(nil, nil)
	private.recordRead([]string{"PRIV"}, "")
	hold := &privateHold{named: []string{"INFRA"}, source: private}
	for topic, want := range map[string]bool{
		privTopic:                                                             true,
		"notifications.dispatch.issue.PRIV-7.>":                               true,
		"notifications.dispatch.issue.*.PRIV-7.>":                             true,
		"notifications.dispatch.issue.>":                                      true,
		"notifications.dispatch.document.PRIV.>":                              true,
		"notifications.role." + privRole:                                      true,
		"notifications.role.INFRA." + privRole:                                true,
		"notifications.role.PRIV.lead-reviewer":                               true,
		"notifications.role.*":                                                true,
		"notifications.legion.priv.controller":                                true,
		"notifications.dispatch.issue.INFRA.>":                                false,
		"notifications.dispatch.issue.*.INFRA-3.>":                            false,
		"notifications.dispatch.issue.PUB.>":                                  false,
		"notifications.role.lead-reviewer":                                    false,
		"notifications.github.acme.widgets.>":                                 false,
		"notifications.team.example-team":                                     false,
		"notifications.agent." + privIntruder:                                 false,
		"notifications.agent.PRIV.ses_someone":                                false,
		"notifications.envoy.exceptions.notifications.dispatch.issue.PRIV.>":  true,
		"notifications.envoy.exceptions.notifications.role.*":                 true,
		"notifications.envoy.exceptions.notifications.dispatch.issue.INFRA.>": false,
	} {
		if got, err := hold.topicRefused(privIntruder, topic); got != want || err != nil {
			t.Errorf("topicRefused(%q) = %v, %v, want %v", topic, got, err, want)
		}
	}
	publicProjects := newPrivateProjects(nil, nil)
	publicProjects.recordRead(nil, "")
	public := &privateHold{named: []string{"INFRA"}, source: publicProjects}
	if got, err := public.topicRefused(privIntruder, "notifications.dispatch.issue.>"); got || err != nil {
		t.Errorf("with no private project, topicRefused of a wildcard = %v, %v, want false", got, err)
	}
	blind := &privateHold{named: []string{"INFRA"}, source: newPrivateProjects(nil, nil)}
	for topic, want := range map[string]error{
		"notifications.dispatch.issue.INFRA.>": nil,
		"notifications.team.example-team":      nil,
		privTopic:                              errPrivateProjectsUnknown,
		"notifications.dispatch.issue.>":       errPrivateProjectsUnknown,
	} {
		if _, err := blind.topicRefused(privIntruder, topic); err != want {
			t.Errorf("with no list it may act on, topicRefused(%q) answers %v, want %v", topic, err, want)
		}
	}
}

// A hold judges each decision by the list as the copy holds it then, not as it held it when the
// request was admitted: a project made private while a request runs is refused for the rest of
// it, a list that outlives its stale bound while a request runs is the 503, and a list that
// answers again serves the request again. The token's own role needs no list throughout.
func TestAPrivateHoldRechecksTheListBeforeEachDecision(t *testing.T) {
	t.Parallel()
	now := time.Now()
	private := newPrivateProjects(nil, logging.New("test"))
	private.now = func() time.Time { return now }
	private.recordRead(nil, "")
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	request = request.WithContext(context.WithValue(request.Context(), brokerCallerKey{}, ciphertoken.Caller{Projects: []string{"INFRA"}}))
	hold := private.holdOf(request)
	if refusal := hold.roleRefusal(privRole); refusal != nil {
		t.Fatalf("a public project's role was refused: %+v", refusal)
	}
	private.recordRead([]string{"PRIV"}, "")
	if refusal := hold.roleRefusal(privRole); refusal == nil || refusal.status != http.StatusForbidden {
		t.Errorf("a hold made before PRIV became private did not refuse its role: %+v", refusal)
	}
	if refused, err := hold.topicRefused(privIntruder, privTopic); !refused || err != nil {
		t.Errorf("a hold made before PRIV became private judged its topic as %v, %v", refused, err)
	}
	now = now.Add(privateProjectsStale + time.Nanosecond)
	if refusal := hold.roleRefusal(privRole); refusal == nil || refusal.status != http.StatusServiceUnavailable {
		t.Errorf("a hold outliving its list did not refuse with 503: %+v", refusal)
	}
	if _, err := hold.topicRefused(privIntruder, privTopic); err != errPrivateProjectsUnknown {
		t.Errorf("a hold outliving its list answered %v for the topic, want an unknown list", err)
	}
	if refusal := hold.roleRefusal("legion-infra-infra-1-architect"); refusal != nil {
		t.Errorf("the token's own role needs no list: %+v", refusal)
	}
	private.recordRead(nil, "")
	if refusal := hold.roleRefusal(privRole); refusal != nil {
		t.Errorf("a hold whose list recovered still refused a public project's role: %+v", refusal)
	}
}

// A session of PRIV alone holds a role of no project. While PRIV is private, an INFRA token's read
// of that role answers as the read of a role no claim holds, the same body it read before any
// claim, so it names neither the holder nor that a holder exists. The controls name the holder:
// PRIV public, a token naming PRIV, and each service credential.
func TestARoleHeldByAPrivateProjectsSessionReadsAsUnclaimed(t *testing.T) {
	t.Parallel()
	const role = "lead-reviewer"
	read := func(t *testing.T, rig *privateRig, token string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodGet, token, "/v1/roles/"+role, "")
	}
	holds := func(t *testing.T, answer *httptest.ResponseRecorder, asked string) {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, asked)
		if !strings.Contains(answer.Body.String(), privOwner) {
			t.Errorf("%s: %s names no holder %s", asked, answer.Body.String(), privOwner)
		}
	}
	setUp := func(t *testing.T) (*privateRig, string) {
		t.Helper()
		rig := newPrivateRig(t)
		owner, _ := rig.ownedPrivRole(t)
		requireStatus(t, rig.claimAs(t, owner, privOwner, role), http.StatusOK, "PRIV's session's claim of a role of no project")
		return rig, owner
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		owner, intruder := rig.ownedPrivRole(t)
		unclaimed := read(t, rig, intruder)
		requireStatus(t, unclaimed, http.StatusNotFound, "the read of a role no claim holds")
		requireStatus(t, rig.claimAs(t, owner, privOwner, role), http.StatusOK, "PRIV's session's claim of a role of no project")
		rig.makePrivate(t, "PRIV")
		hidden := read(t, rig, intruder)
		requireStatus(t, hidden, http.StatusNotFound, "the INFRA token's read of the role PRIV's session holds")
		if hidden.Body.String() != unclaimed.Body.String() {
			t.Errorf("the INFRA token's read of the held role answers %s, want the answer of the role before any claim, %s", hidden.Body.String(), unclaimed.Body.String())
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig, _ := setUp(t)
		holds(t, read(t, rig, rig.namedToken(privIntruder, "INFRA")), "the INFRA token's read while PRIV is public")
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig, _ := setUp(t)
		rig.makePrivate(t, "PRIV")
		holds(t, read(t, rig, rig.personToken("ses_priv_reader", "INFRA", "PRIV")), "the read by a token naming PRIV")
	})
	t.Run("service credentials (control)", func(t *testing.T) {
		t.Parallel()
		rig, _ := setUp(t)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			holds(t, call(http.MethodGet, "/v1/roles/"+role, ""), "the read on "+name)
		}
	})
}

// interestRows is GET of path as answer answered it, by session id.
func readInterestRows(t *testing.T, answer *httptest.ResponseRecorder, path string) map[string]listenerwire.InterestRow {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, path)
	var rows []listenerwire.InterestRow
	if err := json.Unmarshal(answer.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET %s %s: %v", path, answer.Body.String(), err)
	}
	byID := map[string]listenerwire.InterestRow{}
	for _, row := range rows {
		byID[row.SessionID] = row
	}
	return byID
}

// A session whose token names only INFRA reads the interest records. PRIV's own session follows
// PRIV's issues, and a service session follows them beside INFRA's. While PRIV is private the list
// holds no row of PRIV's session and the service session's row holds INFRA's topic alone, with or
// without a subject, so a subject of PRIV's matches no row; the single read of PRIV's session is
// the 404 of a session the registry holds no row for, word for word, and the single read of the
// service session holds no PRIV topic, so a subject of PRIV's matches none of its topics. The
// controls read every row and topic: PRIV public, a token naming PRIV, and each service
// credential.
func TestAPrivateProjectsInterestsAreHiddenFromATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const service = "ses_service_interests"
	const infraTopic = "notifications.dispatch.issue.INFRA.>"
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, privTopic), http.StatusOK, "PRIV's session's registration")
		requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(service, "epoch-1", privTopic, infraTopic)), http.StatusOK, "the service session's registration")
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	shows := func(t *testing.T, read func(path string) *httptest.ResponseRecorder) {
		t.Helper()
		rows := readInterestRows(t, read("/v1/interests/"), "/v1/interests/")
		if !slices.Contains(rows[privOwner].Topics, privTopic) || !slices.Contains(rows[service].Topics, privTopic) {
			t.Errorf("the list holds %+v, want PRIV's session and the service session, each with %s", rows, privTopic)
		}
		requireStatus(t, read("/v1/interests/"+privOwner), http.StatusOK, "the read of PRIV's session's interests")
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		read := func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") }
		for _, path := range []string{"/v1/interests/", "/v1/interests/?subject=" + privEvent} {
			rows := readInterestRows(t, read(path), path)
			if _, shown := rows[privOwner]; shown {
				t.Errorf("GET %s holds PRIV's session's row %+v", path, rows[privOwner])
			}
			if row, shown := rows[service]; shown && slices.Contains(row.Topics, privTopic) {
				t.Errorf("GET %s holds the service session's row with %s: %+v", path, privTopic, row)
			}
		}
		kept := []string{contracts.LegacyAgentSubject(service), infraTopic}
		if row := readInterestRows(t, read("/v1/interests/"), "/v1/interests/")[service]; !slices.Equal(row.Topics, kept) {
			t.Errorf("the list holds the service session with %v, want %v", row.Topics, kept)
		}
		hidden, unknown := read("/v1/interests/"+privOwner), read("/v1/interests/ses_no_such_session")
		requireStatus(t, hidden, http.StatusNotFound, "the read of PRIV's session's interests")
		if hidden.Body.String() != unknown.Body.String() {
			t.Errorf("the read of PRIV's session's interests answers %s, want the answer of a session the registry holds no row for, %s", hidden.Body.String(), unknown.Body.String())
		}
		for path, want := range map[string][]string{
			"/v1/interests/" + service:                           kept,
			"/v1/interests/" + service + "?subject=" + privEvent: {},
		} {
			answer := read(path)
			requireStatus(t, answer, http.StatusOK, path)
			var row listenerwire.InterestRow
			if err := json.Unmarshal(answer.Body.Bytes(), &row); err != nil {
				t.Fatalf("decode GET %s %s: %v", path, answer.Body.String(), err)
			}
			if !slices.Equal(row.Topics, want) {
				t.Errorf("GET %s holds topics %v, want %v", path, row.Topics, want)
			}
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		shows(t, func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") })
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.personToken("ses_priv_reader", "INFRA", "PRIV")
		shows(t, func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") })
	})
	t.Run("service credentials (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		for name, call := range rig.services(t) {
			t.Logf("reading on %s", name)
			shows(t, func(path string) *httptest.ResponseRecorder { return call(http.MethodGet, path, "") })
		}
	})
}

// PRIV's own session registers, following PRIV's issues, and stops. While PRIV is private a session
// whose token names only INFRA reads it, with include=stopped, and its interest record each as a
// session no listener has heard of, word for word, and a send to it is the 404 of such a session:
// nothing is stored on its agent subject and no wake is reported. The controls read the stopped
// session and send to it, the send stored and its wake reported: PRIV public, a token naming PRIV,
// and the shared bearer.
func TestAStoppedPrivateProjectsSessionIsNeitherReadNorSentToByATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	stopped := "/v1/registry/" + privOwner + "?include=stopped"
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, privTopic), http.StatusOK, "PRIV's session's registration")
		requireStatus(t, stopSession(t, rig.mux, privOwner, ""), http.StatusOK, "PRIV's session's stop")
		testwait.Eventually(t, "the known-session record of PRIV's stopped session", func() bool {
			record, recorded := rig.deps.known.Get(privOwner)
			return recorded && slices.Equal(record.ScopeProjects(), []string{"PRIV"})
		})
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	stored := func(t *testing.T, rig *privateRig) bool {
		t.Helper()
		_, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(privOwner))
		if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("read the stream's last message on %s: %v", contracts.LegacyAgentSubject(privOwner), err)
		}
		return err == nil
	}
	reached := func(t *testing.T, rig *privateRig, read, send func(method, path, body string) *httptest.ResponseRecorder) {
		t.Helper()
		answer := read(http.MethodGet, stopped, "")
		requireStatus(t, answer, http.StatusOK, "the read of the stopped session")
		var info listenerwire.StoppedSessionInfo
		if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil || !slices.Contains(info.Topics, privTopic) {
			t.Errorf("the read of the stopped session answers %s, want it with %s", answer.Body.String(), privTopic)
		}
		requireStatus(t, read(http.MethodGet, "/v1/interests/"+privOwner, ""), http.StatusOK, "the read of the stopped session's interests")
		requireStatus(t, send(http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's session"}`, privOwner, privIntruder)), http.StatusOK, "the send to the stopped session")
		if !stored(t, rig) {
			t.Errorf("the send to the stopped session stored nothing on its agent subject")
		}
		awaitWake(t, rig.wakes, wakeKindAgent, privOwner)
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		for path, unknown := range map[string]string{
			stopped:                      "/v1/registry/ses_no_such_session?include=stopped",
			"/v1/interests/" + privOwner: "/v1/interests/ses_no_such_session",
		} {
			hidden, never := rig.call(t, http.MethodGet, token, path, ""), rig.call(t, http.MethodGet, token, unknown, "")
			requireStatus(t, hidden, http.StatusNotFound, "GET "+path)
			if want := strings.ReplaceAll(never.Body.String(), "ses_no_such_session", privOwner); hidden.Body.String() != want {
				t.Errorf("GET %s answers %s, want the answer of a session no listener has heard of, %s", path, hidden.Body.String(), want)
			}
		}
		send := rig.sendTo(t, token, privOwner)
		requireStatus(t, send, http.StatusNotFound, "the send to the stopped session")
		if stored(t, rig) {
			t.Errorf("the refused send stored a message on %s", contracts.LegacyAgentSubject(privOwner))
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, privOwner)
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		}
		reached(t, rig, call, call)
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.personToken(privIntruder, "INFRA", "PRIV")
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.call(t, method, token, path, body)
		}
		reached(t, rig, call, call)
	})
	t.Run("the shared bearer (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.callShared(t, method, path, body)
		}
		reached(t, rig, call, call)
	})
}

// The hand-off's rule for a Legion agent's registry entry, by the project the entry works for: its
// issue's, else the one its role token's claim works for. An agent of PRIV is refused a token that
// names only INFRA while PRIV is private, and an entry that names no project is refused it while
// any project it does not name is private; a token naming PRIV, a public PRIV and an agent of INFRA
// are not refused; and with no list the listener may act on, an agent of a project the token does
// not name is the unknown list's error.
func TestTheHandOffHoldOfAStoppedLegionAgent(t *testing.T) {
	t.Parallel()
	listed := func(projects ...string) *privateProjects {
		copied := newPrivateProjects(nil, logging.New("test"))
		copied.recordRead(projects, "")
		return copied
	}
	private, public, blind := listed("PRIV"), listed(), newPrivateProjects(nil, logging.New("test"))
	privAgent := legionAgentEntry("ses_priv_agent", "PRIV-7", "architect")
	// An entry whose issue names no project is judged by its role token, read as every Legion role
	// is (contracts.RoleClaimOf): by its Legion project token, here priv.
	byRole := legionagents.Entry{SessionID: "ses_priv_role_agent", RoleToken: privRole}
	nameless := legionagents.Entry{SessionID: "ses_nameless_agent"}
	for _, row := range []struct {
		name   string
		named  []string
		source *privateProjects
		agent  legionagents.Entry
		want   error
	}{
		{"an agent of PRIV, PRIV private", []string{"INFRA"}, private, privAgent, errHiddenAgent},
		{"an agent of PRIV by its role token, PRIV private", []string{"INFRA"}, private, byRole, errHiddenAgent},
		{"an agent of no project, PRIV private", []string{"INFRA"}, private, nameless, errHiddenAgent},
		{"an agent of no project, a token naming PRIV", []string{"INFRA", "PRIV"}, private, nameless, nil},
		{"an agent of no project, no project private", []string{"INFRA"}, public, nameless, nil},
		{"an agent of PRIV, a token naming PRIV", []string{"INFRA", "PRIV"}, private, privAgent, nil},
		{"an agent of PRIV, PRIV public", []string{"INFRA"}, public, privAgent, nil},
		{"an agent of INFRA, PRIV private", []string{"INFRA"}, private, legionAgentEntry("ses_infra_agent", "INFRA-7", "architect"), nil},
		{"an agent of PRIV, no list", []string{"INFRA"}, blind, privAgent, errPrivateProjectsUnknown},
	} {
		hold := &privateHold{named: row.named, source: row.source}
		if got := hold.agentRefusal(row.agent); !errors.Is(got, row.want) || (got == nil) != (row.want == nil) {
			t.Errorf("%s: agentRefusal = %v, want %v", row.name, got, row.want)
		}
	}
	var none *privateHold
	if got := none.agentRefusal(privAgent); got != nil {
		t.Errorf("a request the rule does not hold: agentRefusal = %v, want nil", got)
	}
}

// A stopped Legion agent of PRIV that no session store knows - no entry, no known-session record -
// and whose project's daemon answers for it. While PRIV is private, a token naming only INFRA
// that sends to it, with or without the hand-off, is answered as a session no listener has heard
// of: nothing is handed off, nothing stored and no wake reported; and its registry lookup is the
// answer of such a session, word for word, with no handoff. The controls hand the send off, and
// the opted-out send is answered 404 with the agent's wake reported: PRIV public, a token naming
// PRIV, and the shared bearer.
func TestAStoppedLegionAgentOfAPrivateProjectIsNotHandedOffToATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const agent = "ses_priv_legion_agent"
	body := func(optOut bool) string {
		return fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's architect","handoff":%t}`, agent, privIntruder, !optOut)
	}
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		withLegionAgent(t, rig.deps, legionAgentEntry(agent, "PRIV-7", "architect"))
		requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the INFRA session's registration")
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	reached := func(t *testing.T, rig *privateRig, send func(body string) *httptest.ResponseRecorder) {
		t.Helper()
		requireStatus(t, send(body(false)), http.StatusOK, "the send handed to the agent's daemon")
		if count, _ := handoffs(t, rig.harness.client, agent); count != 1 {
			t.Errorf("the stream holds %d hand-offs for %s, want 1", count, agent)
		}
		requireStatus(t, send(body(true)), http.StatusNotFound, "the send that opted out of the hand-off")
		awaitWake(t, rig.wakes, wakeKindAgent, agent)
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.namedToken(privIntruder, "INFRA")
		for _, optOut := range []bool{false, true} {
			answer := rig.call(t, http.MethodPost, token, sendRoute, body(optOut))
			requireStatus(t, answer, http.StatusNotFound, fmt.Sprintf("the INFRA token's send to the agent (opted out %t)", optOut))
			if want := unknownSession(agent); !strings.Contains(answer.Body.String(), want.Error) || strings.Contains(answer.Body.String(), "handoff") {
				t.Errorf("the refused send answers %s, want the answer of a session no listener has heard of", answer.Body.String())
			}
		}
		if count, data := handoffs(t, rig.harness.client, agent); count != 0 {
			t.Errorf("the stream holds %d hand-offs for %s, want none; the last: %s", count, agent, data)
		}
		if _, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(agent)); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Errorf("the refused sends stored a message on %s: %v", contracts.LegacyAgentSubject(agent), err)
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, agent)
		hidden, never := rig.call(t, http.MethodGet, token, "/v1/registry/"+agent, ""), rig.call(t, http.MethodGet, token, "/v1/registry/ses_no_such_session", "")
		if want := strings.ReplaceAll(never.Body.String(), "ses_no_such_session", agent); hidden.Code != http.StatusNotFound || hidden.Body.String() != want {
			t.Errorf("the lookup of the agent answers %d %s, want 404 %s", hidden.Code, hidden.Body.String(), want)
		}
	})
	t.Run("public (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, false)
		token := rig.namedToken(privIntruder, "INFRA")
		if lookup := rig.call(t, http.MethodGet, token, "/v1/registry/"+agent, ""); !strings.Contains(lookup.Body.String(), `"handoff":true`) {
			t.Errorf("the lookup of the agent answers %s, want handoff true", lookup.Body.String())
		}
		reached(t, rig, func(body string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPost, token, sendRoute, body)
		})
	})
	t.Run("a token naming the project (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		token := rig.personToken(privIntruder, "INFRA", "PRIV")
		reached(t, rig, func(body string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPost, token, sendRoute, body)
		})
	})
	t.Run("the shared bearer (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		reached(t, rig, func(body string) *httptest.ResponseRecorder {
			return rig.callShared(t, http.MethodPost, sendRoute, body)
		})
	})
}

// The copy a running listener holds, driven by its loop (privateProjects.run) on ticks the test
// sends and read by nothing else, follows the bucket Dispatch writes. While PRIV is public a token
// naming only INFRA reads PRIV's role and the wildcard its session stored hands it PRIV's event.
// Once PRIV's key is added and a tick has passed, the read is refused and the wildcard hands
// nothing of PRIV's before a marker. Once the key is removed and a tick has passed, both are served
// again, and the session's next frame is a new event of PRIV's, not the one dropped while PRIV was
// private. And a bucket deleted and made again holding only another project's key replaces the
// list the copy held: PRIV's role is read again, and that project's is refused.
func TestARunningCopyFollowsTheBucketItsLoopReads(t *testing.T) {
	t.Parallel()
	const secretRole = "legion-secret-secret-1-architect"
	rig := newPrivateRigWith(t, privateRigOptions{unread: true})
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.private.run(ctx, ticks)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	reads := func(want ...string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the running copy to read %v", want), func() ([]string, bool) {
			select {
			case ticks <- time.Now():
			default:
			}
			projects, ok := rig.private.current()
			return projects, ok && slices.Equal(projects, want)
		})
	}
	reads()
	_, intruder := rig.ownedPrivRole(t)
	standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	requireStatus(t, rig.subscribe(t, intruder, privIntruder, issueWild), http.StatusOK, "the INFRA session's registration of every issue's events")
	readRole := func(role string) int { return rig.call(t, http.MethodGet, intruder, "/v1/roles/"+role, "").Code }
	receives := func(item contracts.Envelope, asked string) {
		t.Helper()
		if frames := receiveFrames(t, standIn, 1); frames[0].item.EventID != item.EventID {
			t.Errorf("%s: the session received %s, want %s", asked, frames[0].item.EventID, item.EventID)
		}
	}

	if code := readRole(privRole); code != http.StatusOK {
		t.Errorf("the read of PRIV's role while PRIV is public answered %d, want 200", code)
	}
	first, _ := rig.storeEvent(t, privEvent)
	receives(first, "PRIV's event while PRIV is public")

	if _, err := rig.bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	reads("PRIV")
	if code := readRole(privRole); code != http.StatusForbidden {
		t.Errorf("the read of PRIV's role once PRIV is private answered %d, want 403", code)
	}
	rig.storeEvent(t, privEvent)
	marker, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, marker)

	if err := rig.bucket.Delete("PRIV"); err != nil {
		t.Fatal(err)
	}
	reads()
	if code := readRole(privRole); code != http.StatusOK {
		t.Errorf("the read of PRIV's role once PRIV is public again answered %d, want 200", code)
	}
	again, _ := rig.storeEvent(t, privEvent)
	receives(again, "PRIV's next event once PRIV is public again")

	if _, err := rig.bucket.Put("PRIV", []byte("private")); err != nil {
		t.Fatal(err)
	}
	reads("PRIV")
	js := rig.harness.client.JS()
	if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	remade := createSyncedBucket(t, js)
	if _, err := remade.Put("SECRET", []byte("private")); err != nil {
		t.Fatal(err)
	}
	reads("SECRET")
	if code := readRole(privRole); code != http.StatusOK {
		t.Errorf("the read of PRIV's role once the bucket was made again without it answered %d, want 200", code)
	}
	if code := readRole(secretRole); code != http.StatusForbidden {
		t.Errorf("the read of SECRET's role once the bucket was made again with it answered %d, want 403", code)
	}
}
