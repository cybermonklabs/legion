package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	privOwner    = "ses_priv_owner"
	privIntruder = "ses_infra_intruder"
	privRole     = "legion-priv-priv-7-architect"
	privTopic    = "notifications.dispatch.issue.PRIV.>"
	privShared   = "private-rule-shared-token"
)

type privateRig struct {
	*edgeRig
	private          *privateProjects
	bucket           natsgo.KeyValue
	shared, identity http.Handler
	issuer           clusterIssuer
	brokers          *brokerTokens
	met              *metrics.Registry
	wakes            *natsgo.Subscription
}

type privateRigOptions struct {
	now          func() time.Time
	unread       bool
	noBucket     bool
	nakDelay     time.Duration
	url          string
	operatorMade bool
	logs         io.Writer
	relay        *relayRig
	clock        clock.Clock
}

func newPrivateRig(t *testing.T) *privateRig {
	t.Helper()
	return newPrivateRigWith(t, privateRigOptions{})
}

func newPrivateRigWith(t *testing.T, options privateRigOptions) *privateRig {
	t.Helper()
	var conn func() *natsgo.Conn
	private := newPrivateProjects(func() *natsgo.Conn { return conn() }, logging.NewWithWriter("test", cmp.Or[io.Writer](options.logs, os.Stderr)))
	if options.now != nil {
		private.now = options.now
	}
	met := metrics.New()
	configure := func(relays *sessionRelays) {
		relays.private, relays.privateWithheld = private, newPrivateWithheldCounter(met)
		outcomes := newDeliveryOutcomes(met)
		relays.delivery.outcomes = outcomes
		outcomes.follow(relays)
		if options.nakDelay > 0 {
			relays.nakDelay = options.nakDelay
		}
		if options.clock != nil {
			relays.clock = options.clock
		}
	}
	var rig *edgeRig
	switch {
	case options.relay != nil:
		rig = newEdgeRigServingOn(t, nil, options.relay, configure)
	case options.url != "":
		rig = newEdgeRigServingOn(t, nil, newRelayRigUnownedOnAs(t, relayRigClient(t, options.url), options.url, relayPauseFirst, relayPauseMax, nil), configure)
	default:
		rig = newEdgeRigServing(t, nil, configure)
	}
	conn = rig.harness.client.Connection
	if options.operatorMade {
		client, err := bus.Connect([]string{rig.url}, bus.WithEnvironment(func(key string) (string, bool) {
			if key == bus.StreamsOperatorMadeEnvVar {
				return "1", true
			}
			return "", false
		}))
		if err != nil {
			t.Fatalf("connect with %s=1: %v", bus.StreamsOperatorMadeEnvVar, err)
		}
		t.Cleanup(client.Close)
		conn = client.Connection
	}
	onStillClock(rig.deps, rig.harness.sessionClock)
	rig.deps.privateProjects = private
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	rig.deps.dispatchPrincipal = listenerListedSubject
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

func (p *privateRig) createBucket(t *testing.T) {
	t.Helper()
	p.bucket = createSyncedBucket(t, p.harness.client.JS())
}

func createUnsyncedBucket(t *testing.T, js natsgo.JetStreamContext) natsgo.KeyValue {
	t.Helper()
	bucket, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	return bucket
}

func createSyncedBucket(t *testing.T, js natsgo.JetStreamContext) natsgo.KeyValue {
	t.Helper()
	bucket := createUnsyncedBucket(t, js)
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
		t.Fatalf("put %s's completion marker: %v", bus.PrivateProjectsBucket, err)
	}
	return bucket
}

func (p *privateRig) rebuildRoutes() {
	logger := p.harness.config.logger
	p.mux = http.NewServeMux()
	registerV1Routes(p.mux, p.deps, "test-machine", logger)
	p.handler = apiAuth(listenerAPIAuth{brokers: p.brokers, logger: logger}, p.mux)
	p.shared = apiAuth(listenerAPIAuth{token: privShared, brokers: p.brokers, logger: logger}, p.mux)
	p.identity = apiAuth(listenerAPIAuth{verifier: p.issuer.verifier, brokers: p.brokers, logger: logger}, p.mux)
}

func (p *privateRig) withheld(t *testing.T, reason string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	p.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return counterValue(t, recorder.Body.String(), `envoy_private_frames_withheld_total{reason="`+reason+`"}`)
}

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

func (p *privateRig) read(t *testing.T) {
	t.Helper()
	p.private.refresh(t.Context())
	if _, ok := p.private.current(); !ok {
		t.Fatal("the copy of the private projects holds no list it may act on after a read")
	}
}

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

func (p *privateRig) callDispatch(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+p.issuer.token(t, listenerListedSubject))
	recorder := httptest.NewRecorder()
	p.identity.ServeHTTP(recorder, request)
	return recorder
}

func (p *privateRig) claimAs(t *testing.T, token, session, role string) *httptest.ResponseRecorder {
	t.Helper()
	return p.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, session, role))
}

func requirePrivateProjectsUnknown(t *testing.T, answer *httptest.ResponseRecorder, what string) {
	t.Helper()
	requireEdgeRefusal(t, answer, http.StatusServiceUnavailable, wantUnknownReason, what)
	if retry := answer.Header().Get("Retry-After"); retry != "1" {
		t.Errorf("%s: Retry-After = %q, want 1", what, retry)
	}
}

func (p *privateRig) sendTo(t *testing.T, token, target string) *httptest.ResponseRecorder {
	t.Helper()
	return p.call(t, http.MethodPost, token, "/v1/messages/send",
		fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's session"}`, target, privIntruder))
}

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

func (p *privateRig) serviceSession(t *testing.T, sessionID string) {
	t.Helper()
	requireStatus(t, p.callDispatch(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", privTopic)), http.StatusOK, "the session's registration by Dispatch")
	requireStatus(t, p.callDispatch(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, privRole)), http.StatusOK, "the session's claim by Dispatch")
}

func (p *privateRig) holder(t *testing.T, role string) string {
	t.Helper()
	held, err := p.deps.registry.RoleClaim(t.Context(), role)
	if err != nil {
		t.Fatalf("read the claim of %s: %v", role, err)
	}
	return held.HolderSessionID
}

func (p *privateRig) ownedPrivRole(t *testing.T) (owner, intruder string) {
	t.Helper()
	owner, intruder = p.namedToken(privOwner, "PRIV"), p.namedToken(privIntruder, "INFRA")
	requireStatus(t, p.subscribe(t, owner, privOwner), http.StatusOK, "the PRIV session's registration")
	requireStatus(t, p.subscribe(t, intruder, privIntruder), http.StatusOK, "the INFRA session's registration")
	requireStatus(t, p.call(t, http.MethodPost, owner, "/v1/roles/set",
		fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, privOwner, privRole)), http.StatusOK, "PRIV's claim of its own role")
	return owner, intruder
}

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
	t.Run("callers without their own token", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.ownedPrivRole(t)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			requireEdgeRefusal(t, call(http.MethodGet, "/v1/roles/"+privRole, ""), http.StatusForbidden, edgeRoleNotInProject, "a read on "+name)
			claim := call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, privIntruder, privRole))
			requireEdgeRefusal(t, claim, http.StatusForbidden, edgeRoleNotInProject, "a claim on "+name)
		}
		requireStatus(t, rig.callDispatch(t, http.MethodGet, "/v1/roles/"+privRole, ""), http.StatusOK, "Dispatch's read")
		requireStatus(t, rig.callDispatch(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, privIntruder, privRole)), http.StatusOK, "Dispatch's claim")
	})
}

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
		requireTopicRefusal(t, registration, edgeTopicNotInProject, privTopic)
		requireStatus(t, rig.subscribe(t, token, privIntruder, topics[1:]...), http.StatusOK, "the registration retaining the wildcard")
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
	t.Run("callers without their own token", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			session := "ses_service_" + strings.ReplaceAll(name, " ", "_")
			requireTopicRefusal(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...)), edgeTopicNotInProject, privTopic)
			requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics[1:]...)), http.StatusOK, "the wildcard registration on "+name)
		}
		requireStatus(t, rig.callDispatch(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration("ses_dispatch_registered", "epoch-1", topics...)), http.StatusOK, "Dispatch's registration")
	})
}

func TestAPublishToAPrivateProjectsRoleLaneIsRefusedToATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	lanes := []string{contracts.RoleSubject("PRIV", privRole), contracts.RoleTopicPrefix + privRole}
	body := func(topic string) string {
		return fmt.Sprintf(`{"topic":%q,"message":"for PRIV's architect","source":"agent","source_session":%q}`, topic, privIntruder)
	}
	publish := func(rig *privateRig, token, topic string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, token, "/v1/messages/publish", body(topic))
	}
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
		reaches(t, standIn, rig.callDispatch(t, http.MethodPost, "/v1/messages/publish", body(lanes[0])), "the marker publish by Dispatch")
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
	t.Run("callers without their own token", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.ownedPrivRole(t)
		standIn := startSessionStandIn(t, rig.url, privOwner, answerDone)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			requireEdgeRefusal(t, call(http.MethodPost, "/v1/messages/publish", body(lanes[0])), http.StatusForbidden, edgeTopicNotInProject, "the publish on "+name)
		}
		reaches(t, standIn, rig.callDispatch(t, http.MethodPost, "/v1/messages/publish", body(lanes[0])), "Dispatch's publish")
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
			offset.Store(int64(documentedStaleBound + time.Minute))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPrivateRigWith(t, row.options)
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the INFRA session's registration")
			const infraAgent, infraStopped = "ses_infra_agent", "ses_infra_stopped"
			rig.placeElsewhere(t, privOwner, "PRIV")
			withLegionAgent(t, rig.deps, legionAgentEntry(infraAgent, "INFRA-3", "architect"))
			registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, infraStopped)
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
				"the agents of an issue of PRIV":       rig.call(t, http.MethodGet, token, "/v1/legion/agents?issue=PRIV-7", ""),
				"the agents of a role of PRIV":         rig.call(t, http.MethodGet, token, "/v1/legion/agents/roles/"+privRole, ""),
			} {
				requireEdgeRefusal(t, answer, http.StatusServiceUnavailable, wantUnknownReason, name)
				if answer.Header().Get("Retry-After") != "1" {
					t.Errorf("%s: Retry-After %q, want 1", name, answer.Header().Get("Retry-After"))
				}
			}
			requireStatus(t, rig.sendTo(t, token, infraAgent), http.StatusOK, "a send to INFRA's own stopped agent")
			requireStatus(t, rig.sendTo(t, token, infraStopped), http.StatusOK, "a send to INFRA's own stopped session")
			requireStatus(t, rig.sendTo(t, token, taskSubagentOf(infraStopped)), http.StatusNotFound, "a send to a task subagent of INFRA's own stopped session")
			requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/legion/agents/sessions/"+infraAgent, ""), http.StatusOK, "a read of INFRA's own agent")
			if own := rig.call(t, http.MethodGet, token, "/v1/registry/"+infraAgent, ""); own.Code != http.StatusNotFound || !strings.Contains(own.Body.String(), `"handoff":true`) {
				t.Errorf("a lookup of INFRA's own stopped agent answers %d %s, want 404 with handoff true", own.Code, own.Body.String())
			}
			for query, status := range map[string]int{"": http.StatusNotFound, "?include=stopped": http.StatusOK, "?view=registration": http.StatusNotFound} {
				requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/registry/"+infraStopped+query, ""), status, "a lookup of INFRA's own stopped session"+query)
			}
			requireStatus(t, rig.claimAs(t, token, privIntruder, "legion-infra-infra-3-architect"), http.StatusOK, "a claim of INFRA's own role")
			requireStatus(t, rig.claimAs(t, token, privIntruder, "lead-reviewer"), http.StatusOK, "a claim of a role of no project")
			requireStatus(t, rig.subscribe(t, token, privIntruder, "notifications.dispatch.issue.INFRA.>"), http.StatusOK, "a registration of INFRA's own topic")
			requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/legion/agents?issue=INFRA-3", ""), http.StatusOK, "the agents of INFRA's own issue")
			for name, call := range rig.services(t) {
				for _, path := range []string{"/v1/sessions", "/v1/interests/", "/v1/registry/" + privOwner, "/v1/roles/" + privRole} {
					requirePrivateProjectsUnknown(t, call(http.MethodGet, path, ""), name+": GET "+path)
				}
			}
			requireStatus(t, rig.subscribe(t, token, privIntruder, issueWild), http.StatusOK, "a wildcard registration while the list is unknown")
			requireStatus(t, rig.callDispatch(t, http.MethodGet, "/v1/sessions", ""), http.StatusOK, "Dispatch's list while the private-project list is unknown")
		})
	}
}

// TestARegistrationRenewsItsOwnProjectsClaimsWhileItCannotReadThePrivateProjects: a heartbeat past
// the stale bound renews a claim of the token's own project and of no project, and a list the
// listener cannot read frees no claim.
func TestARegistrationRenewsItsOwnProjectsClaimsWhileItCannotReadThePrivateProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		role  string
		blind bool
	}{
		{"PRIV's role while the list reads PRIV public (control)", privRole, false},
		{"INFRA's own role past the stale bound", "legion-infra-infra-3-architect", true},
		{"a role of no project past the stale bound", "lead-reviewer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var offset atomic.Int64
			rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the INFRA session's registration")
			requireStatus(t, rig.claimAs(t, token, privIntruder, row.role), http.StatusOK, "the INFRA session's claim while its project is public")
			lane := contracts.RoleTopicPrefix + row.role
			requireLane := func(want bool) {
				t.Helper()
				stored, _, err := rig.deps.registry.FromLeader(t.Context(), privIntruder)
				if err != nil {
					t.Fatalf("control: read the stored topics for %s: %v", privIntruder, err)
				}
				if present := slices.Contains(stored.Topics, lane); present != want {
					t.Fatalf("control: stored topics %v contain the role lane %q: %t, want %t", stored.Topics, lane, present, want)
				}
			}
			requireLane(true)
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe",
				fmt.Sprintf(`{"session_id":%q,"topics":[]}`, privIntruder)), http.StatusOK, "the INFRA session's deregistration")
			requireLane(false)
			if holder := rig.holder(t, row.role); holder != privIntruder {
				t.Fatalf("control: the deregistration left the claim of %s naming %q, want %s still holding it", row.role, holder, privIntruder)
			}
			if row.blind {
				offset.Store(int64(documentedStaleBound + time.Minute))
				if projects, ok := rig.private.current(); ok {
					t.Fatalf("control: past the stale bound the copy still holds a list it may act on: %v", projects)
				}
			}
			before, err := rig.deps.registry.RoleClaim(t.Context(), row.role)
			if err != nil {
				t.Fatalf("read the claim of %s: %v", row.role, err)
			}
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the INFRA session's heartbeat")
			after, err := rig.deps.registry.RoleClaim(t.Context(), row.role)
			if err != nil {
				t.Fatalf("read the claim of %s after the heartbeat: %v", row.role, err)
			}
			if after.HolderSessionID != privIntruder {
				t.Errorf("the heartbeat left the claim of %s naming %q, want %s: a list the listener cannot read frees no claim", row.role, after.HolderSessionID, privIntruder)
			}
			if after.Revision == before.Revision {
				t.Errorf("the heartbeat left the claim of %s at revision %d, want it renewed", row.role, before.Revision)
			}
		})
	}
}

// TestASecondProcessOfASessionCannotTakeARoleItsFirstProcessHoldsThroughAPrivateListOutage: an
// INFRA token's session holds a role of PUB, a project the token does not name, in its first
// process, which keeps sending heartbeats through an outage of the private-project list that
// outlasts the live window. Once the list reads again, the session's second process cannot take the
// role, whether the heartbeats state the role's holder epoch or not, and whether the session's
// interest row still holds the role's lane topic or not. The row judges who holds the role and
// nothing of how the listener keeps it. Its control sends no heartbeat in the outage, and there the
// second process takes the role, so the refusals come from the heartbeats.
func TestASecondProcessOfASessionCannotTakeARoleItsFirstProcessHoldsThroughAPrivateListOutage(t *testing.T) {
	t.Parallel()
	const role = "legion-pub-pub-4-architect"
	for _, row := range []struct {
		name      string
		heartbeat bool
		states    bool
		// laneLeft is whether the session's interest row still holds the role's lane topic in the
		// outage, as the claim left it; without it the session deregistered its topics first.
		laneLeft bool
	}{
		{"its heartbeats state no holder epoch, its row holding no lane of the role", true, false, false},
		{"its heartbeats state no holder epoch, its row holding the role's lane", true, false, true},
		{"its heartbeats state the role's holder epoch, its row holding the role's lane", true, true, true},
		{"it sends no heartbeat in the outage (control)", false, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var offset atomic.Int64
			rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
			token := rig.namedToken(privIntruder, "INFRA")
			register := func(epochs map[string]uint64) *httptest.ResponseRecorder {
				t.Helper()
				var body map[string]any
				if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1")), &body); err != nil {
					t.Fatal(err)
				}
				body["client_instance_id"] = holdingProcess
				if epochs != nil {
					body["holder_epochs"] = epochs
				}
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))
			}
			claim := func(process string) *httptest.ResponseRecorder {
				t.Helper()
				return rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"client_instance_id":%q}`, privIntruder, role, process))
			}
			requireStatus(t, register(nil), http.StatusOK, "the first process's registration")
			requireStatus(t, claim(holdingProcess), http.StatusOK, "the first process's claim while PUB reads public")
			held, err := rig.deps.registry.RoleClaim(t.Context(), role)
			if err != nil || held.HolderSessionID != privIntruder || held.ClientInstanceID != holdingProcess {
				t.Fatalf("UNKNOWN: the claim of %s is %+v (%v), not the first process's, so the row tests nothing", role, held, err)
			}
			if !row.laneLeft {
				requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe",
					fmt.Sprintf(`{"session_id":%q,"topics":[]}`, privIntruder)), http.StatusOK, "the session's deregistration")
			}
			stored, _, err := rig.deps.registry.FromLeader(t.Context(), privIntruder)
			if err != nil {
				t.Fatalf("UNKNOWN: read the session's stored topics: %v", err)
			}
			if lane := slices.ContainsFunc(stored.Topics, func(topic string) bool {
				return strings.HasPrefix(topic, contracts.RoleTopicPrefix) && strings.HasSuffix(topic, role)
			}); lane != row.laneLeft {
				t.Fatalf("UNKNOWN: the session's stored topics %v hold a lane of %s: %t, want %t", stored.Topics, role, lane, row.laneLeft)
			}
			offset.Store(int64(documentedStaleBound + time.Minute))
			if projects, ok := rig.private.current(); ok {
				t.Fatalf("UNKNOWN: past the stale bound the copy still holds a list it may act on, %v, so there is no outage", projects)
			}
			// The outage outlasts the live window: the claim's last renewal is older than it, as it
			// is when nothing renews the claim for that long.
			ageRoleClaim(t, rig.deps, role, 2*roleClaimLiveWindow(rig.deps))
			if row.heartbeat {
				var epochs map[string]uint64
				if row.states {
					epochs = map[string]uint64{role: max(held.HolderEpoch(), 1)}
				}
				answer := register(epochs)
				t.Logf("the first process's heartbeat in the outage answered %d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			}
			offset.Store(0)
			rig.read(t)

			answer := claim(secondProcess)

			after, err := rig.deps.registry.RoleClaim(t.Context(), role)
			if err != nil {
				t.Fatalf("read the claim of %s: %v", role, err)
			}
			wantProcess := secondProcess
			if row.heartbeat {
				wantProcess = holdingProcess
			}
			if after.HolderSessionID != privIntruder || after.ClientInstanceID != wantProcess {
				t.Errorf("once the list read again, the second process's claim answered %d %s and the claim names %q's process %q; want %q's process %q",
					answer.Code, strings.TrimSpace(answer.Body.String()), after.HolderSessionID, after.ClientInstanceID, privIntruder, wantProcess)
			}
			if !row.heartbeat {
				requireStatus(t, answer, http.StatusOK, "the second process's claim without a heartbeat from the first process")
			}
		})
	}
}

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
		for name, call := range rig.services(t) {
			unscoped, entry, registration := reads(rig, func(path string) *httptest.ResponseRecorder { return call(http.MethodGet, path, "") })
			if _, shown := unscoped[privOwner]; shown || entry != http.StatusNotFound || registration != http.StatusNotFound {
				t.Errorf("%s reads PRIV's session: listed %t, entry %d, registration %d; want hidden, 404 and 404", name, shown, entry, registration)
			}
			if _, shown := unscoped[privIntruder]; !shown {
				t.Errorf("%s's list omitted the public INFRA session", name)
			}
			if row := unscoped[service]; slices.Contains(row.Roles, privRole) || slices.Contains(row.Topics, privTopic) {
				t.Errorf("%s's list disclosed PRIV's role or topic: %+v", name, row)
			}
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
		{"Dispatch account (control)", true, func(rig *privateRig, path string) *httptest.ResponseRecorder {
			return rig.callDispatch(t, http.MethodGet, path, "")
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

func TestAListFilterThatMatchesOnlyASessionTheCallerMayNotSeeAnswersAsOneThatMatchesNothing(t *testing.T) {
	t.Parallel()
	const (
		shown                   = "ses_infra_shown"
		hiddenTitle, hiddenDir  = "title-of-the-priv-session", "/work/dir-of-the-priv-session"
		shownTitle, shownDir    = "title-of-the-infra-session", "/work/dir-of-the-infra-session"
		hiddenTopic, shownTopic = "notifications.slack.priv-channel.>", "notifications.slack.infra-channel.>"
	)
	filters := []struct{ name, matchesHidden, matchesNothing, matchesShown string }{
		{"title", "/v1/sessions?title=" + hiddenTitle, "/v1/sessions?title=title-of-no-session", "/v1/sessions?title=" + shownTitle},
		{"dir", "/v1/sessions?dir=" + hiddenDir, "/v1/sessions?dir=/work/dir-of-no-session", "/v1/sessions?dir=" + shownDir},
		{"ids", "/v1/sessions?ids=" + privOwner, "/v1/sessions?ids=ses_no_such_session", "/v1/sessions?ids=" + shown},
		{"subject", "/v1/interests/?subject=" + url.QueryEscape("notifications.slack.priv-channel.message"),
			"/v1/interests/?subject=" + url.QueryEscape("notifications.slack.no-channel.message"),
			"/v1/interests/?subject=" + url.QueryEscape("notifications.slack.infra-channel.message")},
	}
	listedIDs := func(t *testing.T, answer *httptest.ResponseRecorder, path string) []string {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, "GET "+path)
		var rows []struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &rows); err != nil || rows == nil {
			t.Fatalf("decode GET %s %s: %v; want an array", path, answer.Body.String(), err)
		}
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.SessionID)
		}
		return ids
	}
	for _, state := range []struct {
		name    string
		options privateRigOptions
		known   bool
	}{
		{"the list known", privateRigOptions{}, true},
		{"the list unknown", privateRigOptions{unread: true}, false},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, state.options)
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the INFRA session's registration")
			for _, placed := range []struct{ id, title, dir, project, topic string }{
				{privOwner, hiddenTitle, hiddenDir, "PRIV", hiddenTopic},
				{shown, shownTitle, shownDir, "INFRA", shownTopic},
			} {
				entry := session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Title: placed.title, Dir: placed.dir, Projects: []string{placed.project}}
				if err := rig.deps.sessions.Put(placed.id, entry); err != nil {
					t.Fatalf("register %s on another listener: %v", placed.id, err)
				}
				if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: placed.id, MachineID: "shared-listener"}, []string{placed.topic}); err != nil {
					t.Fatalf("write %s's interest row: %v", placed.id, err)
				}
			}
			if state.known {
				rig.makePrivate(t, "PRIV")
			}
			read := func(path string) *httptest.ResponseRecorder { return rig.call(t, http.MethodGet, token, path, "") }
			for _, filter := range filters {
				t.Run(filter.name, func(t *testing.T) {
					hidden, nothing := read(filter.matchesHidden), read(filter.matchesNothing)
					t.Logf("GET %s: %d %s; GET %s: %d %s", filter.matchesHidden, hidden.Code, strings.TrimSpace(hidden.Body.String()),
						filter.matchesNothing, nothing.Code, strings.TrimSpace(nothing.Body.String()))
					if hidden.Code != nothing.Code || hidden.Body.String() != nothing.Body.String() || !maps.EqualFunc(hidden.Header(), nothing.Header(), slices.Equal) {
						t.Errorf("GET %s answered %d %v %s, want the answer of GET %s, %d %v %s", filter.matchesHidden, hidden.Code, hidden.Header(), hidden.Body.String(),
							filter.matchesNothing, nothing.Code, nothing.Header(), nothing.Body.String())
					}
					matched := read(filter.matchesShown)
					if !state.known {
						requirePrivateProjectsUnknown(t, nothing, "GET "+filter.matchesNothing)
						requirePrivateProjectsUnknown(t, matched, "GET "+filter.matchesShown)
						return
					}
					if ids := listedIDs(t, nothing, filter.matchesNothing); len(ids) != 0 {
						t.Errorf("GET %s lists %v, want none", filter.matchesNothing, ids)
					}
					if ids := listedIDs(t, matched, filter.matchesShown); !slices.Equal(ids, []string{shown}) {
						t.Errorf("GET %s lists %v, want [%s]", filter.matchesShown, ids, shown)
					}
				})
			}
		})
	}
}

func TestASendToAPrivateProjectsSessionIsRefusedToATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	message := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's session"}`, privOwner, privIntruder)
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
		reaches(t, standIn, rig.callDispatch(t, http.MethodPost, sendRoute, message), "the marker send by Dispatch")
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
	t.Run("callers without their own token", func(t *testing.T) {
		t.Parallel()
		rig, standIn := setUp(t, true)
		for name, call := range rig.services(t) {
			requireStatus(t, call(http.MethodPost, sendRoute, message), http.StatusNotFound, "the send on "+name)
		}
		reaches(t, standIn, rig.callDispatch(t, http.MethodPost, sendRoute, message), "Dispatch's send")
	})
}

func TestWhatTheCopyReadsFromEachBucketAHubCanHold(t *testing.T) {
	t.Parallel()
	writerSeed, writerPublic := testnats.User(t)
	staticSeed, staticPublic := testnats.User(t)
	calloutSeed, calloutPublic := testnats.User(t)
	static := natsgrant.Listener("private-reader", storeWords)
	callout := natsgrant.Listener("private-reader", storeWords)
	callout.Publish = append(callout.Publish, natsgrant.PrivateProjectsRead()...)
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: writerPublic, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: staticPublic, Publish: static.Publish, Subscribe: static.Subscribe},
		testnats.StaticUser{NKey: calloutPublic, Publish: callout.Publish, Subscribe: callout.Subscribe},
	), []string{"-js"}, false)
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
	if projects, ok := read(writer, false); ok {
		t.Errorf("a missing bucket gives a list it may act on, %v, want none", projects)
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
	if projects, ok := read(writer, false); ok {
		t.Errorf("a bucket with no completion marker gives a list it may act on, %v, want none", projects)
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

// wantUnknownReason is the wire reason of the 503 a listener answers while it holds no list of
// private projects it may act on, as clients and the docs read it. The tests spell it here rather
// than read privateProjectsUnknown, so a change of the production constant fails them.
const wantUnknownReason = "private_projects_unknown"

// documentedStaleBound is how long a listener keeps serving its last synced listing after a read
// fails, as ARCHITECTURE.md states it, and documentedUnknownLine the WARN line it logs while it
// holds no list. The tests spell them here rather than read privateProjectsStale and
// privateProjectsUnknownLine, so a change of either production constant fails them.
const (
	documentedStaleBound  = 30 * time.Second
	documentedUnknownLine = "listener holds no list of private projects it may act on"
)

func TestTheListenerListsAgainAfterARewindWithEqualCounters(t *testing.T) {
	t.Parallel()
	const stream = "KV_" + bus.PrivateProjectsBucket
	server, uri := testnats.Start(t)
	admin := func() natsgo.JetStreamContext {
		t.Helper()
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		return js
	}
	put := func(js natsgo.JetStreamContext, key, value string) *natsgo.StreamInfo {
		t.Helper()
		if _, err := js.Publish("$KV."+bus.PrivateProjectsBucket+"."+key, []byte(value)); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	js := admin()
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	conn := testnats.Connect(t, uri, func(options *natsgo.Options) error {
		options.AllowReconnect, options.MaxReconnect, options.ReconnectWait = true, -1, 50*time.Millisecond
		return nil
	})
	t.Cleanup(conn.Close)
	private := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
	requireRead := func(want ...string) {
		t.Helper()
		testwait.Eventually(t, "a read that reaches the server", func() bool {
			private.refresh(t.Context())
			return !private.failing
		})
		if got, ok := private.current(); !ok || !slices.Equal(got, want) {
			t.Fatalf("the listener reads private projects %v (a list: %t), want %v", got, ok, want)
		}
	}

	put(js, "AA", "1 committed")
	kept := put(js, bus.PrivateProjectsSyncedKey, "2026-12-21T00:00:00Z")
	listed := put(js, "BB", "1 committed")
	requireRead("AA", "BB")
	server.CutStream(t, stream, func(int64) int64 { return int64(kept.State.Bytes) })
	again := put(admin(), "CC", "1 committed")
	if !again.Created.Equal(listed.Created) || again.State.FirstSeq != listed.State.FirstSeq ||
		again.State.LastSeq != listed.State.LastSeq || again.State.Msgs != listed.State.Msgs {
		t.Fatalf("control: the stream of %v holds %+v, want that of %v with the counters of %+v", again.Created, again.State, listed.Created, listed.State)
	}
	requireRead("AA", "CC")
}

func TestAListenerNamesAMissingPrivateProjectsBucketAgainEachMinute(t *testing.T) {
	t.Parallel()
	const missingBucket = "KV_envoy_private_projects is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: " +
		"the topology Job makes it from its table, and a change to the Job's pod template runs the Job again (nats: bucket not found)"
	for _, row := range []struct {
		name     string
		unsynced bool
		cause    string
	}{
		{"a missing bucket", false, missingBucket},
		{"a bucket with no completion marker", true, `the bucket holds no "synced" completion marker`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{noBucket: true, operatorMade: true})
			if row.unsynced {
				createUnsyncedBucket(t, rig.harness.client.JS())
			}
			logs := &logtest.Buffer{}
			rig.private.logger = logging.NewWithWriter("test", logs)
			start := time.Now()
			now := start
			rig.private.now = func() time.Time { return now }
			var named []time.Duration
			for lines := 0; now.Sub(start) <= 2*time.Minute; now = now.Add(privateProjectsRefresh) {
				rig.private.refresh(t.Context())
				got := 0
				for _, line := range logtest.JSONLines(t, logs.String()) {
					if line["level"] == "WARN" && line["msg"] == documentedUnknownLine && line["error"] == row.cause {
						got++
					}
				}
				if got > lines {
					lines = got
					named = append(named, now.Sub(start))
				}
			}
			if want := []time.Duration{0, 30 * time.Second, time.Minute, 90 * time.Second, 2 * time.Minute}; !slices.Equal(named, want) {
				t.Fatalf("over two minutes the listener named %s at %v, want %v:\n%s", row.name, named, want, logs.String())
			}
		})
	}
}

func TestThePrivateProjectsReaderHoldsNoListOverAMissingBucketWhateverTheOperatorMadeSetting(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	for _, setting := range []string{"", "1"} {
		t.Run(fmt.Sprintf("%s=%q", bus.StreamsOperatorMadeEnvVar, setting), func(t *testing.T) {
			lookup := func(key string) (string, bool) {
				if key == bus.StreamsOperatorMadeEnvVar {
					return setting, true
				}
				return "", false
			}
			client, err := bus.Connect([]string{url}, bus.WithEnvironment(lookup))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			private := privateProjectsFor(config.Service{}, client, logging.New("test"), lookup)
			private.refresh(t.Context())
			if projects, acts := private.current(); acts || len(projects) != 0 {
				t.Errorf("over a hub with no %s the reader holds %v (a list it may act on: %t), want no list", bus.PrivateProjectsBucket, projects, acts)
			}
		})
	}
}

func TestAColdListenerOnAnOperatorMadeHubKnowsNoListBeforeTheFirstSyncedListing(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{noBucket: true, operatorMade: true})
	const claimant = "ses_operator_made_claimant"
	token := rig.namedToken(claimant, "INFRA")
	requireUnknown := func(role, over string) {
		t.Helper()
		rig.private.refresh(t.Context())
		if unknown := rig.private.unknown(); unknown != 1 {
			t.Errorf("%s: envoy_private_projects_unknown reads %d, want 1", over, unknown)
		}
		requirePrivateProjectsUnknown(t, rig.claimAs(t, token, claimant, role), "the INFRA token's claim of a PUB role over "+over)
	}
	requireStatus(t, rig.subscribe(t, token, claimant), http.StatusOK, "the claimant's registration")
	requireUnknown("legion-pub-pub-1-architect", "a missing bucket")
	requireStatus(t, rig.claimAs(t, token, claimant, "legion-infra-infra-1-architect"), http.StatusOK, "control: the INFRA token's claim of INFRA's role")
	requirePrivateProjectsUnknown(t, rig.callShared(t, http.MethodGet, "/v1/sessions", ""), "the shared bearer's list of sessions")
	requireStatus(t, rig.callDispatch(t, http.MethodGet, "/v1/sessions", ""), http.StatusOK, "Dispatch's list of sessions")
	bucket := createUnsyncedBucket(t, rig.harness.client.JS())
	requireUnknown("legion-pub-pub-2-architect", "a bucket with no completion marker")
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	rig.read(t)
	requireStatus(t, rig.claimAs(t, token, claimant, "legion-pub-pub-3-architect"), http.StatusOK, "the INFRA token's claim of a PUB role once the bucket is finished")
}

func TestAColdListenerHoldsUnnamedProjectsUnknownUntilASyncedListing(t *testing.T) {
	t.Parallel()
	rig := newPrivateRigWith(t, privateRigOptions{noBucket: true})
	const claimant, service = "ses_cold_claimant", "ses_cold_service"
	token := rig.namedToken(claimant, "INFRA")
	requireStatus(t, rig.subscribe(t, token, claimant), http.StatusOK, "the claimant's registration")
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(service, "epoch-1")), http.StatusOK, "the service's registration")
	requireUnknown := func(t *testing.T, answer *httptest.ResponseRecorder, what string) {
		t.Helper()
		requireEdgeRefusal(t, answer, http.StatusServiceUnavailable, wantUnknownReason, what)
		if retry := answer.Header().Get("Retry-After"); retry != "1" {
			t.Errorf("%s: Retry-After = %q, want 1", what, retry)
		}
	}
	checkColdClaim := func(t *testing.T) {
		requireStatus(t, rig.claimAs(t, token, claimant, "legion-infra-infra-1-architect"), http.StatusOK, "control: the INFRA token's claim of its own role")
		// The shared bearer has no broker token of its own, so it names no private project, and
		// with no list it cannot tell PUB from a private project; Dispatch's verified principal
		// keeps access.
		claim := fmt.Sprintf(`{"session_id":%q,"role":%q}`, service, "legion-pub-pub-3-architect")
		requireUnknown(t, rig.callShared(t, http.MethodPost, "/v1/roles/set", claim), "the shared bearer's claim of a PUB role")
		requireStatus(t, rig.callDispatch(t, http.MethodPost, "/v1/roles/set", claim), http.StatusOK, "control: Dispatch's claim of a PUB role")
		requireUnknown(t, rig.claimAs(t, token, claimant, privRole), "the INFRA token's claim of a PRIV role")
	}
	rig.private.refresh(t.Context())
	t.Run("missing bucket", checkColdClaim)
	if _, err := rig.harness.client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	rig.private.refresh(t.Context())
	t.Run("unsynced bucket", checkColdClaim)
	if err := rig.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatalf("delete %s: %v", bus.PrivateProjectsBucket, err)
	}
	rig.private.refresh(t.Context())
	t.Run("bucket deleted before the first sync", checkColdClaim)
	createSyncedBucket(t, rig.harness.client.JS())
	rig.read(t)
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
	requireUnknown(t, rig.claimAs(t, token, claimant, "legion-pub-pub-6-architect"), "a claim after the completion marker disappears")
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	rig.read(t)
	if err := rig.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	rig.private.refresh(t.Context())
	requireUnknown(t, rig.claimAs(t, token, claimant, "legion-pub-pub-7-architect"), "a claim after the synced bucket disappears")
}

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
	if !strings.Contains(answer.Body.String(), wantUnknownReason) {
		t.Errorf("claim after purge answered %s, want private_projects_unknown", answer.Body.String())
	}
}

func TestThePrivateTopicRuleOfATokenNamingINFRA(t *testing.T) {
	t.Parallel()
	private := newPrivateProjects(nil, nil)
	private.recordRead([]string{"PRIV"}, "", private.now())
	hold := &privateHold{allowed: []string{"INFRA"}, source: private}
	for topic, want := range map[string]bool{
		privTopic:                                                             true,
		"notifications.dispatch.issue.PRIV-7.>":                               true,
		"notifications.dispatch.issue.*.PRIV-7.>":                             true,
		"notifications.dispatch.issue.>":                                      false,
		"notifications.dispatch.document.PRIV.>":                              true,
		"notifications.role." + privRole:                                      true,
		"notifications.role.INFRA." + privRole:                                true,
		"notifications.role.PRIV.lead-reviewer":                               true,
		"notifications.role.*":                                                false,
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
		"notifications.envoy.exceptions.notifications.role.*":                 false,
		"notifications.envoy.exceptions.notifications.dispatch.issue.INFRA.>": false,
	} {
		if got, err := hold.topicRefused(privIntruder, topic); got != want || err != nil {
			t.Errorf("topicRefused(%q) = %v, %v, want %v", topic, got, err, want)
		}
	}
	publicProjects := newPrivateProjects(nil, nil)
	publicProjects.recordRead(nil, "", publicProjects.now())
	public := &privateHold{allowed: []string{"INFRA"}, source: publicProjects}
	if got, err := public.topicRefused(privIntruder, "notifications.dispatch.issue.>"); got || err != nil {
		t.Errorf("with no private project, topicRefused of a wildcard = %v, %v, want false", got, err)
	}
	blind := &privateHold{allowed: []string{"INFRA"}, source: newPrivateProjects(nil, nil)}
	for topic, want := range map[string]error{
		"notifications.dispatch.issue.INFRA.>": nil,
		"notifications.team.example-team":      nil,
		privTopic:                              errPrivateProjectsUnknown,
		"notifications.dispatch.issue.>":       nil,
	} {
		if _, err := blind.topicRefused(privIntruder, topic); err != want {
			t.Errorf("with no list it may act on, topicRefused(%q) answers %v, want %v", topic, err, want)
		}
	}
}

func TestAPrivateHoldRechecksTheListBeforeEachDecision(t *testing.T) {
	t.Parallel()
	now := time.Now()
	private := newPrivateProjects(nil, logging.New("test"))
	private.now = func() time.Time { return now }
	private.recordRead(nil, "", private.now())
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	request = request.WithContext(context.WithValue(request.Context(), brokerCallerKey{}, ciphertoken.Caller{Projects: []string{"INFRA"}}))
	hold := private.holdOf(request)
	if refusal := hold.roleRefusal(privRole); refusal != nil {
		t.Fatalf("a public project's role was refused: %+v", refusal)
	}
	private.recordRead([]string{"PRIV"}, "", private.now())
	if refusal := hold.roleRefusal(privRole); refusal == nil || refusal.status != http.StatusForbidden {
		t.Errorf("a hold made before PRIV became private did not refuse its role: %+v", refusal)
	}
	if refused, err := hold.topicRefused(privIntruder, privTopic); !refused || err != nil {
		t.Errorf("a hold made before PRIV became private judged its topic as %v, %v", refused, err)
	}
	now = now.Add(documentedStaleBound + time.Nanosecond)
	if refusal := hold.roleRefusal(privRole); refusal == nil || refusal.status != http.StatusServiceUnavailable {
		t.Errorf("a hold outliving its list did not refuse with 503: %+v", refusal)
	}
	if _, err := hold.topicRefused(privIntruder, privTopic); err != errPrivateProjectsUnknown {
		t.Errorf("a hold outliving its list answered %v for the topic, want an unknown list", err)
	}
	if refusal := hold.roleRefusal("legion-infra-infra-1-architect"); refusal != nil {
		t.Errorf("the token's own role needs no list: %+v", refusal)
	}
	private.recordRead(nil, "", private.now())
	if refusal := hold.roleRefusal(privRole); refusal != nil {
		t.Errorf("a hold whose list recovered still refused a public project's role: %+v", refusal)
	}
}

func TestAPrivateHoldsRoleRuleJudgesOnlyWhatTheListShows(t *testing.T) {
	t.Parallel()
	now := time.Now()
	private := newPrivateProjects(nil, logging.New("test"))
	private.now = func() time.Time { return now }
	private.recordRead([]string{"PRIV"}, "", now)
	hold := &edgeTopicHold{private: &privateHold{allowed: []string{"INFRA"}, source: private}}
	const pubRole, infraRole, noProjectRole = "legion-pub-pub-4-architect", "legion-infra-infra-3-architect", "lead-reviewer"
	// answer is what the rule says of a role: held, or an error that it cannot judge the role.
	type answer struct {
		held    bool
		unknown bool
	}
	check := func(when string, want map[string]answer) {
		t.Helper()
		for role, want := range want {
			held, err := hold.roleRule()(store.RoleClaimKeyOf(role))
			if err != nil && !errors.Is(err, errPrivateProjectsUnknown) {
				t.Fatalf("the rule answered %v for %s, want nil or an unknown list", err, role)
			}
			got := answer{held: held && err == nil, unknown: err != nil}
			if got != want {
				t.Errorf("%s, the rule answers %s %+v, want %+v", when, role, got, want)
			}
		}
	}
	held, refused, unknown := answer{held: true}, answer{}, answer{unknown: true}
	read := map[string]answer{
		privRole:      refused,
		pubRole:       held,
		infraRole:     held,
		noProjectRole: held,
	}
	check("with the list read", read)
	// The list's last usable moment is just before its stale bound; the bound itself is left out,
	// so the test holds whether the list ends at the bound or just after it.
	now = now.Add(documentedStaleBound - time.Nanosecond)
	check("just before the stale bound", read)
	now = now.Add(2 * time.Nanosecond)
	// Past the bound the rule cannot judge an unnamed project's role, so the release frees
	// nothing (store.ReleaseRefusedRoleClaims).
	check("past the stale bound", map[string]answer{
		privRole:      unknown,
		pubRole:       unknown,
		infraRole:     held,
		noProjectRole: held,
	})
}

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
	t.Run("callers without their own token", func(t *testing.T) {
		t.Parallel()
		rig, _ := setUp(t)
		rig.makePrivate(t, "PRIV")
		for name, call := range rig.services(t) {
			requireStatus(t, call(http.MethodGet, "/v1/roles/"+role, ""), http.StatusNotFound, "the read on "+name)
		}
		holds(t, rig.callDispatch(t, http.MethodGet, "/v1/roles/"+role, ""), "Dispatch's read")
	})
}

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
		for name, call := range rig.services(t) {
			rows := readInterestRows(t, call(http.MethodGet, "/v1/interests/", ""), name+": the interest list")
			if _, shown := rows[privOwner]; shown {
				t.Errorf("%s's list disclosed PRIV's session", name)
			}
			if row := rows[service]; !slices.Equal(row.Topics, kept) {
				t.Errorf("%s's list holds the public service topics %v, want %v", name, row.Topics, kept)
			}
			requireStatus(t, call(http.MethodGet, "/v1/interests/"+privOwner, ""), http.StatusNotFound, name+": PRIV's interests")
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
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		shows(t, func(path string) *httptest.ResponseRecorder { return rig.callDispatch(t, http.MethodGet, path, "") })
	})
}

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
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		call := func(method, path, body string) *httptest.ResponseRecorder {
			return rig.callDispatch(t, method, path, body)
		}
		reached(t, rig, call, call)
	})
}

func TestTheHandOffHoldOfAStoppedLegionAgent(t *testing.T) {
	t.Parallel()
	listed := func(projects ...string) *privateProjects {
		copied := newPrivateProjects(nil, logging.New("test"))
		copied.recordRead(projects, "", copied.now())
		return copied
	}
	private, public, blind := listed("PRIV"), listed(), newPrivateProjects(nil, logging.New("test"))
	privAgent := legionAgentEntry("ses_priv_agent", "PRIV-7", "architect")
	byRole := legionagents.Entry{SessionID: "ses_priv_role_agent", RoleToken: privRole}
	nameless := legionagents.Entry{SessionID: "ses_nameless_agent"}
	for _, row := range []struct {
		name   string
		named  []string
		source *privateProjects
		agent  legionagents.Entry
		want   error
	}{
		{"an agent of PRIV, PRIV private", []string{"INFRA"}, private, privAgent, errHidden},
		{"an agent of PRIV by its role token, PRIV private", []string{"INFRA"}, private, byRole, errHidden},
		{"an agent of no project, PRIV private", []string{"INFRA"}, private, nameless, errHidden},
		{"an agent of no project, a token naming PRIV", []string{"INFRA", "PRIV"}, private, nameless, nil},
		{"an agent of no project, no project private", []string{"INFRA"}, public, nameless, nil},
		{"an agent of PRIV, a token naming PRIV", []string{"INFRA", "PRIV"}, private, privAgent, nil},
		{"an agent of PRIV, PRIV public", []string{"INFRA"}, public, privAgent, nil},
		{"an agent of INFRA, PRIV private", []string{"INFRA"}, private, legionAgentEntry("ses_infra_agent", "INFRA-7", "architect"), nil},
		{"an agent of PRIV, no list", []string{"INFRA"}, blind, privAgent, errPrivateProjectsUnknown},
	} {
		hold := &privateHold{allowed: row.named, source: row.source}
		if got := hold.agentRefusal(row.agent); !errors.Is(got, row.want) || (got == nil) != (row.want == nil) {
			t.Errorf("%s: agentRefusal = %v, want %v", row.name, got, row.want)
		}
	}
	var none *privateHold
	if got := none.agentRefusal(privAgent); got != nil {
		t.Errorf("a request the rule does not hold: agentRefusal = %v, want nil", got)
	}
}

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
	t.Run("Dispatch account (control)", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		reached(t, rig, func(body string) *httptest.ResponseRecorder {
			return rig.callDispatch(t, http.MethodPost, sendRoute, body)
		})
	})
}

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

var privateListLosses = []struct {
	name    string
	lose    func(*testing.T, *privateRig)
	restore func(t *testing.T, js natsgo.JetStreamContext, private ...string)
}{
	{"the bucket is deleted", func(t *testing.T, rig *privateRig) {
		t.Helper()
		if err := rig.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
			t.Fatalf("delete %s: %v", bus.PrivateProjectsBucket, err)
		}
	}, func(t *testing.T, js natsgo.JetStreamContext, private ...string) {
		t.Helper()
		bucket := createSyncedBucket(t, js)
		for _, project := range private {
			if _, err := bucket.Put(project, []byte("private")); err != nil {
				t.Fatalf("make %s private: %v", project, err)
			}
		}
	}},
	{"its completion marker is deleted", func(t *testing.T, rig *privateRig) {
		t.Helper()
		if err := rig.bucket.Delete(bus.PrivateProjectsSyncedKey); err != nil {
			t.Fatalf("delete %s's completion marker: %v", bus.PrivateProjectsBucket, err)
		}
	}, func(t *testing.T, js natsgo.JetStreamContext, private ...string) {
		t.Helper()
		bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
		if err != nil {
			t.Fatalf("open %s: %v", bus.PrivateProjectsBucket, err)
		}
		for _, project := range private {
			if _, err := bucket.Put(project, []byte("private")); err != nil {
				t.Fatalf("make %s private: %v", project, err)
			}
		}
		if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
			t.Fatalf("put %s's completion marker: %v", bus.PrivateProjectsBucket, err)
		}
	}},
}

func TestAListenerThatStartsAfterThePrivateListIsLostKnowsNoList(t *testing.T) {
	t.Parallel()
	for _, row := range privateListLosses {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seen := newPrivateRig(t)
			const claimant, laterClaimant = "ses_list_lost_claimant", "ses_list_lost_later"
			seenToken := seen.namedToken(claimant, "INFRA")
			requireStatus(t, seen.subscribe(t, seenToken, claimant), http.StatusOK, "the claimant's registration")
			requireStatus(t, seen.claimAs(t, seenToken, claimant, "legion-pub-pub-1-architect"), http.StatusOK, "control: the INFRA token's claim of a PUB role while the list reads")
			row.lose(t, seen)
			seen.private.refresh(t.Context())
			requirePrivateProjectsUnknown(t, seen.claimAs(t, seenToken, claimant, "legion-pub-pub-2-architect"), "the listener that saw the list, once it is lost")

			later := newPrivateRigWith(t, privateRigOptions{url: seen.url, noBucket: true})
			later.private.refresh(t.Context())
			if projects, ok := later.private.current(); ok {
				t.Errorf("the listener that started after the list was lost acts on %v as the private projects, want no list", projects)
			}
			if got := later.private.unknown(); got != 1 {
				t.Errorf("the listener that started after the list was lost reads envoy_private_projects_unknown %d, want 1", got)
			}
			laterToken := later.namedToken(laterClaimant, "INFRA")
			requireStatus(t, later.subscribe(t, laterToken, laterClaimant), http.StatusOK, "the claimant's registration at the listener that started later")
			requireStatus(t, later.claimAs(t, laterToken, laterClaimant, "legion-infra-infra-1-architect"), http.StatusOK, "control: the INFRA token's claim of INFRA's role")
			requirePrivateProjectsUnknown(t, later.claimAs(t, laterToken, laterClaimant, "legion-pub-pub-3-architect"), "the listener that started after the list was lost")

			row.restore(t, seen.harness.client.JS())
			later.read(t)
			requireStatus(t, later.claimAs(t, laterToken, laterClaimant, "legion-pub-pub-4-architect"), http.StatusOK, "the INFRA token's claim of a PUB role once the list is synced again")
		})
	}
}
