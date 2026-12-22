package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func edgeProcessCall(t *testing.T, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	origin := "http://127.0.0.1:" + strconv.Itoa(edge.port)
	request, err := http.NewRequest(method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", bearerPrefix+token)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answer)
}

// Two edge replicas, A and B, serve PRIV beside a shared listener, which takes the role lane. An
// edge session registers through A, and A relays its agent messages. The session then claims a
// role of PRIV through B: the claim renews the session's record with B's machine, which moves the
// session's relay from A to B, and B relays the session on the projects of the claim's own token,
// so its next agent message and a message to its role, which the shared listener forwards to its
// agent subject, both reach it before it registers again. The controls: the session's agent
// message reaches it through A before the claim, and a claim through B of a role of another
// project is refused and moves nothing.
func TestARoleClaimOnAnotherEdgeReplicaKeepsDelivery(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	shared := startListenerProcess(t, binary, uri, "replica-claim-shared")
	shared.waitHealthy(t)
	shared.WaitForOutput(t, `"msg":"role lane subscribed"`)
	const sessionID, role = "ses_replica_claim", "PRIV.replica-reviewer"
	const tokenID = "replica-claim-token"
	token := testAgentToken()
	dispatch := serveEdgeIdentity(t, map[string]edgeTokenAnswer{
		token: {Kind: "agent", Owner: "person@example.com", TokenID: tokenID, Projects: []string{edgeProject}},
	})
	a := startEdgeListenerProcess(t, binary, uri, "replica-claim-edge-a", dispatch.URL)
	b := startEdgeListenerProcess(t, binary, uri, "replica-claim-edge-b", dispatch.URL)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the shared listener's output:\n%s", shared.Output.String())
			t.Logf("replica A's output:\n%s", a.Output.String())
			t.Logf("replica B's output:\n%s", b.Output.String())
		}
	})
	a.waitHealthy(t)
	b.waitHealthy(t)

	subject, err := bus.EdgeDeliverSubject(tokenID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	standIn := startSessionStandInSubject(t, testnats.Connect(t, uri), sessionID, subject, answerDone)
	consumers := observeConsumers(t, uri)
	publisher := connectPublisher(t, uri)
	agentSubject := contracts.LegacyAgentSubject(sessionID)

	if status, body := edgeProcessCall(t, a, token, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1")); status != http.StatusOK {
		t.Fatalf("the session's registration through A: status %d %s", status, body)
	}
	before := newEnvelope("agent", agentSubject, "before the claim")
	publish(t, publisher, before)
	frames := standIn.collect(t, 1, 20*time.Second)
	requireFrames(t, frames, before)
	// B must take over after A's acknowledgement and saved consumer state reach NATS;
	// otherwise a legitimate redelivery of the "before" frame can mask the move.
	awaitAcked(t, consumers, sessionID, frames[0].seq)
	awaitSessionConsumerStored(t, publisher.Conn, sessionID)

	refused := fmt.Sprintf(`{"session_id":%q,"role":"INFRA.replica-reviewer"}`, sessionID)
	if status, body := edgeProcessCall(t, b, token, http.MethodPost, "/v1/roles/set", refused); status != http.StatusForbidden || !strings.Contains(body, edgeRoleNotInProject) {
		t.Fatalf("the session's claim of an INFRA role through B: status %d %s, want 403 %s", status, body, edgeRoleNotInProject)
	}
	claim := fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role)
	if status, body := edgeProcessCall(t, b, token, http.MethodPost, "/v1/roles/set", claim); status != http.StatusOK {
		t.Fatalf("the session's claim of %s through B: status %d %s", role, status, body)
	}
	// A gives the session up once its copy of the record names B, so a message stored from here
	// on is B's to relay or nobody's.
	a.WaitForOutput(t, `"reason":"session_not_ours"`)

	after := newEnvelope("agent", agentSubject, "after the claim")
	publish(t, publisher, after)
	// The claim moved the relay from A to B, and B's restart kept the consumer past the "before"
	// frame the session acknowledged, so the "after" frame is the next one to reach the session:
	// no frame is lost across the relay handoff, and none the session already wrote comes again.
	requireEventuallyDelivered(t, standIn, after, 20*time.Second)

	const summary = "to the role claimed through B"
	roleMessage := newEnvelope("agent", contracts.RoleTopicPrefix+role, summary)
	publish(t, publisher, roleMessage)
	forwarded := requireEventuallyDelivered(t, standIn, roleMessage, 20*time.Second, after).item
	if forwarded.PayloadSummary != summary || forwarded.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the session was relayed %q on %s, want %q on %s", forwarded.PayloadSummary, forwarded.Topic, summary, contracts.RoleTopicPrefix+role)
	}
}

// Hold the relay's retry clock still so only the role claim's wake can deliver the pending frame.
func TestAnEdgeRoleClaimResumesARelayWaitingForAFreshDispatchAnswer(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Truncate(time.Millisecond))
	rig := newEdgeRigServing(t, []string{edgeProject}, func(relays *sessionRelays) { relays.clock = fake })
	const sessionID, role = "ses_claim_resume", "legion-priv-priv-31-tester"
	token := testAgentToken()
	dispatch := serveEdgeIdentity(t, map[string]edgeTokenAnswer{
		token: {Kind: "agent", Owner: "person@example.com", TokenID: "token-" + sessionID, Projects: []string{edgeProject}},
	})
	handler := apiAuth(listenerAPIAuth{
		edgeTokens: agenttoken.New(agenttoken.Options{DispatchURL: dispatch.URL, HTTPClient: dispatch.Client(), Clock: fake}),
		logger:     rig.harness.config.logger,
	}, rig.mux)
	post := func(path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, edgeAgentRequest(http.MethodPost, token, path, body))
		return response
	}
	standIn := rig.standIn(t, sessionID)
	register := func() *httptest.ResponseRecorder {
		return post("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	}
	requireStatus(t, register(), http.StatusOK, "the session's first registration")
	agent := contracts.LegacyAgentSubject(sessionID)
	first, seq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, 20*time.Second), first)
	awaitAcked(t, observeConsumers(t, rig.url), sessionID, seq)

	fake.Set(fake.Now().Add(agenttoken.AnswerLife))
	pending, _ := rig.storeEvent(t, agent)
	retry := fake.Now().Add(relayRetryFirst)
	testwait.Eventually(t, "the relay to hold the frame and arm its retry", func() bool {
		return slices.ContainsFunc(fake.Armed(), retry.Equal)
	})

	requireStatus(t, post("/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role)),
		http.StatusOK, "the claim of "+role)
	if relayFrameArrives(standIn, pending, 20*time.Second) {
		return
	}
	t.Errorf("the role claim did not resume the relay of message %s before the retry timer", pending.EventID)
	requireStatus(t, register(), http.StatusOK, "the control registration")
	requireFrames(t, standIn.collect(t, 1, 20*time.Second), pending)
}
