//go:build natslive

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEdgeForwardedAgentTokenIsAdmittedOnlyFromTheEdge holds R1's second half on two shared
// listeners of one hub, each started from its settings with the edge hop's verifier of its own
// (ENVOY_EDGE_ACCOUNTS, ENVOY_AGENT_TOKEN_DISPATCH_URL, ENVOY_EDGE_HOP_OIDC_ISSUER,
// ENVOY_EDGE_HOP_OIDC_AUDIENCE), whose issuer is not the one ENVOY_OIDC_ISSUER names.
//
// The closed listener also takes the shared token, projected tokens of ENVOY_OIDC_ISSUER for the
// account ENVOY_OIDC_ACCOUNTS lists, and broker tokens:
//
//   - the edge's proven hop with an accepted agent token is admitted and held to the token's
//     projects: its registration of a seen project's topic is served, its registration of another
//     project's topic is refused topic_not_in_project, and its session list shows its own session
//     and not an in-house session the shared token registered;
//   - the same agent token is refused 401 with the body every unknown credential gets with no edge
//     credential, beside a hop token of an account ENVOY_EDGE_ACCOUNTS does not list, beside a
//     token of the ordinary issuer for the edge's own account, beside the shared token, beside a
//     broker token, and as a plain bearer; a revoked token beside a proven hop is refused 401;
//   - the edge's proven hop with no agent token is refused 403: an edge account only forwards;
//   - a broker token, an OIDC caller and the shared token are served, and a request with no
//     credential refused 401, as today.
//
// The open listener sets no ENVOY_API_TOKEN and no ENVOY_OIDC_* (the plan's condition of
// dispatch://INFRA-8301/comment/8b7f487e-6258-40a2-8dfe-9f41876c6490): the edge hop's verifier
// does not close it, so a caller with no credential is served and registers a session as today,
// while an agent token with no proven hop, or beside an unlisted account's hop, is refused 401,
// and the proven hop is admitted.
func TestEdgeForwardedAgentTokenIsAdmittedOnlyFromTheEdge(t *testing.T) {
	t.Parallel()
	const (
		seen        = "PSEEN"
		unseen      = "PUNSEEN"
		edgeSession = "ses_forwarded_edge"
		inHouse     = "ses_forwarded_inhouse"
		openSession = "ses_forwarded_open"
	)
	binary := cmdtest.Build(t, "envoy-listener")
	dispatch := newEdgeAgentDispatch(t)
	hub := startEdgeAgentHub(t, dispatch, []string{edgeAgentShared, edgeAgentOpenShared}, nil)
	hop := newEdgeAgentHop(t)
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster")
	broker := ciphertokentest.NewStubBroker(t)
	brokerCaller := ciphertokentest.NewCaller(t)
	accountFile := filepath.Join(t.TempDir(), "broker-account-token")
	if err := os.WriteFile(accountFile, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatalf("write the broker account token: %v", err)
	}

	held := cmdtest.HoldPort(t)
	origin := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	closed := startEdgeAgentProcessOn(t, held, binary, "the closed shared listener", edgeAgentShared, slices.Concat([]string{
		"NATS_URLS=" + hub.url,
		bus.ServiceTokenFileEnvVar + "=" + hub.tokens[edgeAgentShared],
		"ENVOY_API_TOKEN=" + listenerTestToken,
		"ENVOY_OIDC_ISSUER=" + cluster.URL(),
		"ENVOY_OIDC_AUDIENCE=" + listenerTestAudience,
		"ENVOY_OIDC_ACCOUNTS=" + listenerListedSubject,
		"ENVOY_AGENT_SECRETS_URL=" + broker.Server.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + accountFile,
		"ENVOY_PUBLIC_URL=" + origin,
	}, hop.env(dispatch, edgeAgentMachineA))...)
	open := startEdgeAgentProcess(t, binary, "the open shared listener", edgeAgentOpenShared, slices.Concat([]string{
		"NATS_URLS=" + hub.url,
		bus.ServiceTokenFileEnvVar + "=" + hub.tokens[edgeAgentOpenShared],
	}, hop.env(dispatch, edgeAgentMachineA))...)
	awaitReadyz(t, closed)
	awaitReadyz(t, open)

	token := newEdgeAgentCredential(t, "ada", "tok-forwarded", seen)
	revoked := newEdgeAgentCredential(t, "ada", "tok-forwarded-revoked", seen)
	dispatch.live(t, token)
	dispatch.live(t, revoked)
	dispatch.revoke(revoked)
	brokerToken := "broker-access-token-of-ses_forwarded_broker"
	answer := sessionAnswer("ses_forwarded_broker", "ada@example.com", brokerCaller.JKT())
	answer.Projects = []string{seen}
	answer.ExpiresAt = time.Now().Add(time.Hour).Unix()
	broker.Says(brokerToken, answer)

	edgeHop := hop.token(t, edgeAgentAccount(edgeAgentMachineA))
	unlistedHop := hop.token(t, edgeAgentAccount("example-edge-unlisted"))
	clusterAsHop := cluster.Mint(t, clusterKey, cluster.Claims(edgeAgentAccount(edgeAgentMachineA), edgeAgentHopAudience))
	clusterCaller := cluster.Mint(t, clusterKey, cluster.Claims(listenerListedSubject, listenerTestAudience))
	withAgentToken := func(authorization string, credential edgeAgentCredential) http.Header {
		header := http.Header{listenerwire.AgentTokenHeader: {credential.token}}
		if authorization != "" {
			header.Set("Authorization", authorization)
		}
		return header
	}
	brokerHeader := func(method, path string) http.Header {
		signed := brokerCaller.Signed(t, method, origin+path, brokerToken)
		return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
	}
	client := newEdgeAgentClient()

	t.Run("closed listener", func(t *testing.T) {
		if status, _, body := client.call(t, closed.port, http.MethodPost, "/v1/interests/subscribe",
			consumerRegistration(inHouse, "epoch-"+inHouse, issueTopic(unseen, unseen+"-1")), bearer(listenerTestToken)); status != http.StatusOK {
			t.Fatalf("the in-house registration of %s on the shared token was answered %d %s", inHouse, status, body)
		}

		t.Run("the edge's proven hop with an accepted token is admitted and held", func(t *testing.T) {
			proven := withAgentToken("Bearer "+edgeHop, token)
			if status, _, body := client.call(t, closed.port, http.MethodPost, "/v1/interests/subscribe",
				consumerRegistration(edgeSession, "epoch-"+edgeSession, issueTopic(seen, seen+"-1")), proven); status != http.StatusOK {
				t.Fatalf("the forwarded registration of %s with token %s following project %s, which the token sees, was answered %d %s", edgeSession, token.id, seen, status, body)
			}
			status, _, body := client.call(t, closed.port, http.MethodPost, "/v1/interests/subscribe",
				consumerRegistration(edgeSession, "epoch-"+edgeSession, issueTopic(unseen, unseen+"-1")), proven)
			requireEdgeRefusalReason(t, status, body, http.StatusForbidden, edgeTopicNotInProject,
				"the forwarded registration of "+edgeSession+" with token "+token.id+" following project "+unseen+", which the token does not see")
			status, _, listed := client.call(t, closed.port, http.MethodGet, "/v1/sessions", "", proven)
			if status != http.StatusOK || !strings.Contains(listed, edgeSession) {
				t.Errorf("the forwarded GET /v1/sessions with token %s was answered %d %s, want 200 naming its own session %s", token.id, status, listed, edgeSession)
			}
			requireMentionsNone(t, listed, "the forwarded GET /v1/sessions with token "+token.id+" (held to "+seen+")", inHouse, unseen)
			if _, _, all := client.call(t, closed.port, http.MethodGet, "/v1/sessions", "", bearer(listenerTestToken)); !strings.Contains(all, inHouse) {
				t.Errorf("control: the shared token's GET /v1/sessions does not name the in-house session %s: %s", inHouse, all)
			}
		})

		// A session of the token's project that an in-house caller registered, following a GitHub
		// topic, is shown to the agent token's read with none of its GitHub topics, which name a
		// repository (edgeScope.topics). Control: the in-house caller's own read shows the topic.
		t.Run("an agent token's read shows no GitHub topic of an in-house session of its project", func(t *testing.T) {
			const brokerSession, github = "ses_forwarded_broker", "notifications.github.acme.site.pr.>"
			if status, _, body := client.call(t, closed.port, http.MethodPost, "/v1/interests/subscribe",
				consumerRegistration(brokerSession, "epoch-"+brokerSession, issueTopic(seen, seen+"-3"), github),
				brokerHeader(http.MethodPost, "/v1/interests/subscribe")); status != http.StatusOK {
				t.Fatalf("the in-house registration of %s on a broker token listing %s, following %s, was answered %d %s", brokerSession, seen, github, status, body)
			}
			// The answer's JSON escapes the topic's '>', so the control matches the text before it.
			if _, _, own := client.call(t, closed.port, http.MethodGet, "/v1/sessions", "", brokerHeader(http.MethodGet, "/v1/sessions")); !strings.Contains(own, strings.TrimSuffix(github, ">")) {
				t.Fatalf("control: the broker token's own GET /v1/sessions does not show %s's topic %s: %s", brokerSession, github, own)
			}
			status, _, listed := client.call(t, closed.port, http.MethodGet, "/v1/sessions", "", withAgentToken("Bearer "+edgeHop, token))
			if status != http.StatusOK || !strings.Contains(listed, brokerSession) {
				t.Fatalf("the forwarded GET /v1/sessions with token %s was answered %d %s, want 200 naming %s, a session of its project %s", token.id, status, listed, brokerSession, seen)
			}
			if strings.Contains(listed, "notifications.github.") {
				t.Errorf("the forwarded GET /v1/sessions with token %s shows a GitHub topic: %s", token.id, listed)
			}
		})

		for _, row := range []struct {
			name   string
			header http.Header
		}{
			{name: "the agent token with no edge credential", header: withAgentToken("", token)},
			{name: "the agent token beside a hop token of an account ENVOY_EDGE_ACCOUNTS does not list", header: withAgentToken("Bearer "+unlistedHop, token)},
			{name: "the agent token beside the ordinary issuer's token for the edge's account", header: withAgentToken("Bearer "+clusterAsHop, token)},
			{name: "the agent token beside the shared token", header: withAgentToken("Bearer "+listenerTestToken, token)},
			{name: "the agent token beside a broker token", header: func() http.Header {
				header := brokerHeader(http.MethodGet, "/v1/sessions")
				header.Set(listenerwire.AgentTokenHeader, token.token)
				return header
			}()},
			{name: "the agent token as a plain bearer", header: bearer(token.token)},
			{name: "a revoked agent token beside the edge's proven hop", header: withAgentToken("Bearer "+edgeHop, revoked)},
			{name: "no credential", header: http.Header{}},
		} {
			status, _, body := client.call(t, closed.port, http.MethodGet, "/v1/sessions", "", row.header)
			requireUnknownCredential(t, status, body, "GET /v1/sessions on the closed shared listener with "+row.name)
			requireMentionsNone(t, body, "GET /v1/sessions on the closed shared listener with "+row.name, edgeSession, inHouse, seen, unseen)
		}

		if status, _, body := client.call(t, closed.port, http.MethodGet, "/v1/sessions", "", bearer(edgeHop)); status != http.StatusForbidden {
			t.Errorf("GET /v1/sessions on the closed shared listener with the edge's proven hop and no agent token: answered %d %s, want 403: an edge account only forwards", status, strings.TrimSpace(body))
		}

		for _, row := range []struct {
			name   string
			header http.Header
		}{
			{name: "a broker token", header: brokerHeader(http.MethodGet, "/v1/sessions")},
			{name: "an OIDC caller", header: bearer(clusterCaller)},
			{name: "the shared token", header: bearer(listenerTestToken)},
		} {
			if status, _, body := client.call(t, closed.port, http.MethodGet, "/v1/sessions", "", row.header); status != http.StatusOK {
				t.Errorf("GET /v1/sessions on the closed shared listener with %s: answered %d %s, want 200, its admission today", row.name, status, strings.TrimSpace(body))
			}
		}
	})

	t.Run("open listener", func(t *testing.T) {
		if status, _, body := client.call(t, open.port, http.MethodGet, "/v1/sessions", "", http.Header{}); status != http.StatusOK {
			t.Errorf("GET /v1/sessions on the open shared listener with no credential: answered %d %s, want 200: the edge hop's verifier must not close a listener open to its callers", status, strings.TrimSpace(body))
		}
		if status, _, body := client.call(t, open.port, http.MethodPost, "/v1/interests/subscribe",
			consumerRegistration(openSession, "epoch-"+openSession, issueTopic(unseen, unseen+"-2")), http.Header{}); status != http.StatusOK {
			t.Errorf("the registration of %s on the open shared listener with no credential: answered %d %s, want 200, as today", openSession, status, strings.TrimSpace(body))
		}
		for _, row := range []struct {
			name   string
			header http.Header
		}{
			{name: "the agent token with no edge credential", header: withAgentToken("", token)},
			{name: "the agent token beside a hop token of an account ENVOY_EDGE_ACCOUNTS does not list", header: withAgentToken("Bearer "+unlistedHop, token)},
		} {
			status, _, body := client.call(t, open.port, http.MethodGet, "/v1/sessions", "", row.header)
			requireUnknownCredential(t, status, body, "GET /v1/sessions on the open shared listener with "+row.name)
			requireMentionsNone(t, body, "GET /v1/sessions on the open shared listener with "+row.name, openSession, edgeSession, inHouse)
		}
		if status, _, body := client.call(t, open.port, http.MethodGet, "/v1/sessions", "", withAgentToken("Bearer "+edgeHop, token)); status != http.StatusOK {
			t.Errorf("GET /v1/sessions on the open shared listener with the edge's proven hop and token %s: answered %d %s, want 200", token.id, status, strings.TrimSpace(body))
		}
	})
}
