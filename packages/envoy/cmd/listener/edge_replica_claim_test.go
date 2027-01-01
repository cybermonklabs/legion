package main

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func edgeProcessCall(t *testing.T, caller *ciphertokentest.Caller, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	origin := "http://127.0.0.1:" + strconv.Itoa(edge.port)
	signed := caller.Signed(t, method, origin+path, token)
	request, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s %s: read the answer: %v", method, path, err)
	}
	return response.StatusCode, string(answer)
}

func TestARoleClaimOnAnotherEdgeReplicaKeepsDelivery(t *testing.T) {
	t.Parallel()
	binary := heldRequestWaitListenerBinary(t)
	uri := testnats.URL(t)
	shared := startListenerProcess(t, binary, uri, "replica-claim-shared")
	shared.waitHealthy(t)
	shared.WaitForOutput(t, `"msg":"role lane subscribed"`)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	a := startEdgeListenerProcess(t, binary, uri, "replica-claim-edge-a", edgeProject, broker.Server.URL, edgeAccountToken)
	b := startEdgeListenerProcess(t, binary, uri, "replica-claim-edge-b", edgeProject, broker.Server.URL, edgeAccountToken)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the shared listener's output:\n%s", shared.Output.String())
			t.Logf("replica A's output:\n%s", a.Output.String())
			t.Logf("replica B's output:\n%s", b.Output.String())
		}
	})
	a.waitHealthy(t)
	b.waitHealthy(t)

	const sessionID, role = "ses_replica_claim", "PRIV.replica-reviewer"
	token := "access-token-of-" + sessionID
	answer := sessionAnswer(sessionID, "outside@example.com", caller.JKT())
	answer.Projects = []string{edgeProject}
	broker.Says(token, answer)
	standIn := startSessionStandIn(t, uri, sessionID, answerDone)
	consumers := observeConsumers(t, uri)
	publisher := connectPublisher(t, uri)
	agentSubject := contracts.LegacyAgentSubject(sessionID)

	if status, body := edgeProcessCall(t, caller, a, token, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1")); status != http.StatusOK {
		t.Fatalf("the session's registration through A: status %d %s", status, body)
	}
	before := newEnvelope("agent", agentSubject, "before the claim")
	publish(t, publisher, before)
	frames := standIn.collect(t, 1, 20*time.Second)
	requireFrames(t, frames, before)
	awaitAcked(t, consumers, sessionID, frames[0].seq)
	awaitSessionConsumerStored(t, publisher.Conn, sessionID)

	refused := fmt.Sprintf(`{"session_id":%q,"role":"INFRA.replica-reviewer"}`, sessionID)
	if status, body := edgeProcessCall(t, caller, b, token, http.MethodPost, "/v1/roles/set", refused); status != http.StatusForbidden || !strings.Contains(body, edgeRoleNotInProject) {
		t.Fatalf("the session's claim of an INFRA role through B: status %d %s, want 403 %s", status, body, edgeRoleNotInProject)
	}
	claim := fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role)
	if status, body := edgeProcessCall(t, caller, b, token, http.MethodPost, "/v1/roles/set", claim); status != http.StatusOK {
		t.Fatalf("the session's claim of %s through B: status %d %s", role, status, body)
	}
	a.WaitForOutput(t, `"reason":"session_not_ours"`)

	after := newEnvelope("agent", agentSubject, "after the claim")
	publish(t, publisher, after)
	requireEventuallyDelivered(t, standIn, after, 20*time.Second)

	const summary = "to the role claimed through B"
	roleMessage := newEnvelope("agent", contracts.RoleTopicPrefix+role, summary)
	publish(t, publisher, roleMessage)
	forwarded := requireEventuallyDelivered(t, standIn, roleMessage, 20*time.Second, after).item
	if forwarded.PayloadSummary != summary || forwarded.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the session was relayed %q on %s, want %q on %s", forwarded.PayloadSummary, forwarded.Topic, summary, contracts.RoleTopicPrefix+role)
	}
}

func (r *edgeRig) endRelayForWantOfAnAdmission(t *testing.T, sessionID string) {
	t.Helper()
	const held = "edge relay holds the session's messages in its consumer until the session registers or claims a role through this listener"
	const stopped = "session relay stopped"
	count := func(level, prefix string) int {
		n := 0
		for _, line := range edgeLogLines(r.harness.logs.String(), level, prefix) {
			if line["session_id"] == sessionID {
				n++
			}
		}
		return n
	}

	r.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(string) bool { return true })
	r.relays.clearOwned(nil)
	testwait.Eventually(t, "the session's relay to stop", func() bool { return count("INFO", stopped)+count("WARN", stopped) > 0 })
	r.relays.setOwned(endlessTerm())
	testwait.Eventually(t, "the session's relay to end for want of an admission", func() bool { return count("INFO", held) > 0 })
}

func TestAnEdgeRoleClaimResumesARelayRunThatEndedForWantOfAnAdmission(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	const sessionID, role = "ses_claim_resume", "legion-priv-priv-31-tester"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the session's registration")
	first, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.collect(t, 1, 30*time.Second), first)
	awaitAcked(t, rig.consumers, sessionID, firstSeq)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	rig.endRelayForWantOfAnAdmission(t, sessionID)

	claim := rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
	requireStatus(t, claim, http.StatusOK, "the claim of "+role)
	if _, admitted := rig.deps.consumers.admissions.of(sessionID); !admitted {
		t.Fatalf("UNKNOWN: the claim recorded no admission, so the test does not reach the ended run")
	}
	second, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	if relayFrameArrives(standIn, second, 30*time.Second) {
		t.Logf("after the claim: the session's message %s reached it", second.EventID)
		return
	}
	t.Errorf("after a role claim through the replica, the session's message %s reached it in no 30 s: the ended run was not resumed", second.EventID)
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the control registration")
	requireFrames(t, standIn.collect(t, 1, 30*time.Second), second)
	t.Logf("CONTROL: the registration after the window delivered %s", second.EventID)
}
