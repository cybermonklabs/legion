package main

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// edgeProcessCall sends a /v1 request to the listener process edge under token, signed by caller
// as an agent's client signs one, and returns the status and body it answered. The request ends
// where a wait of the test gives up (testwait.Context), with no timeout of the client's own.
func edgeProcessCall(t *testing.T, caller *ciphertokentest.Caller, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	origin := "http://127.0.0.1:" + strconv.Itoa(edge.port)
	signed := caller.Signed(t, method, origin+path, token)
	request, err := http.NewRequestWithContext(testwait.Context(t), method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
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
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, before)
	// The claim below moves the relay to B, which restarts the session's consumer at its ack
	// floor. Until the server has taken A's ack of this frame, the move can send it again: A gives
	// back the frames it holds unacknowledged, and B's restart, finding the frame still awaiting
	// its ack, deletes the consumer and creates it again at the floor. A delete that soon after
	// the delivery can also meet the consumer's state write still under way, which fails the
	// create (awaitSessionConsumerStored). So the row waits for the server to take A's ack, and
	// then for the consumer's stored state: A then holds nothing, and B's restart keeps the
	// consumer and starts past this frame.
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
	// A gives the session up once its copy of the record names B, so a message stored from here
	// on is B's to relay or nobody's.
	a.WaitForOutput(t, `"reason":"session_not_ours"`)

	after := newEnvelope("agent", agentSubject, "after the claim")
	publish(t, publisher, after)
	// The claim moved the relay from A to B, and B's restart kept the consumer past the "before"
	// frame the session acknowledged, so the "after" frame is the next one to reach the session:
	// no frame is lost across the relay handoff, and none the session already wrote comes again.
	receiveDelivered(t, standIn, after)

	const summary = "to the role claimed through B"
	roleMessage := newEnvelope("agent", contracts.RoleTopicPrefix+role, summary)
	publish(t, publisher, roleMessage)
	forwarded := receiveDelivered(t, standIn, roleMessage, after).item
	if forwarded.PayloadSummary != summary || forwarded.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the session was relayed %q on %s, want %q on %s", forwarded.PayloadSummary, forwarded.Topic, summary, contracts.RoleTopicPrefix+role)
	}
}

// receiveDelivered waits, through testwait, for the frame carrying want to reach the stand-in and
// returns it. A frame carrying one of allowRedelivered's events is a legitimate at-least-once
// redelivery - a relay handoff gives the server back the frames the old relay held unacked, which
// the new relay then delivers again, and the client dedupes - so it is passed over; any other event
// fails the test, since it is a frame the session must never see.
func receiveDelivered(t *testing.T, s *sessionStandIn, want contracts.Envelope, allowRedelivered ...contracts.Envelope) relayedFrame {
	t.Helper()
	for {
		frame := testwait.Receive(t, "the "+want.EventID+" frame for the session", s.frames)
		switch {
		case frame.item.EventID == want.EventID:
			return frame
		case slices.ContainsFunc(allowRedelivered, func(item contracts.Envelope) bool { return item.EventID == frame.item.EventID }):
		default:
			t.Fatalf("the session received %s on %s, want the %s frame; only a redelivery of an earlier frame is allowed", frame.item.EventID, frame.item.Topic, want.EventID)
		}
	}
}

// M4: a role claim through a replica whose relay run for the session had ended for want of an
// admission. The claim records the admission and renews the entry, but the entry's change is a
// relayCheck, which starts no ended run (sessionRelays.apply), so without a resume the session's
// messages wait until its next registration, which this row never sends. The run is made to end
// as a replica's restart ends it: the admission is forgotten and the relays lose and regain the
// durable binding, so the run started again finds no admission. The refresh then sends the resume
// a registration sends (api.go, the roleSetHandler write), which starts the ended run, so the
// message stored after the claim reaches the session; without the resume nothing else starts the
// run, and the shared wait for that message fails naming it. Control: the relay delivers the
// session's first message before the admission is lost.
func TestAnEdgeRoleClaimResumesARelayRunThatEndedForWantOfAnAdmission(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const sessionID, role = "ses_claim_resume", "legion-priv-priv-31-tester"
	const held = "edge relay holds the session's messages in its consumer until the session registers or claims a role through this listener"
	const stopped = "session relay stopped"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the session's registration")
	first, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), first)

	count := func(level, prefix string) int {
		n := 0
		for _, line := range edgeLogLines(rig.harness.logs.String(), level, prefix) {
			if line["session_id"] == sessionID {
				n++
			}
		}
		return n
	}

	rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(string) bool { return true })
	rig.relays.setOwned(false)
	testwait.Until(t, "the session's relay to stop", func() (int, bool) {
		n := count("INFO", stopped) + count("WARN", stopped)
		return n, n > 0
	})
	rig.relays.setOwned(true)
	testwait.Until(t, "the session's relay to end for want of an admission", func() (int, bool) {
		n := count("INFO", held)
		return n, n > 0
	})

	claim := rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
	requireStatus(t, claim, http.StatusOK, "the claim of "+role)
	if _, admitted := rig.deps.consumers.admissions.of(sessionID); !admitted {
		t.Fatalf("UNKNOWN: the claim recorded no admission, so the test does not reach the ended run")
	}
	second, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	// The frames before second's, a redelivery of the first among them, are passed over, as the
	// relay publishes every frame unjudged.
	what := "the session's message " + second.EventID + " after a role claim through the replica, which must resume the ended run"
	for frame := testwait.Receive(t, what, standIn.frames); frame.item.EventID != second.EventID; frame = testwait.Receive(t, what, standIn.frames) {
		t.Logf("passed over frame %d:%s before %s", frame.seq, frame.item.EventID, second.EventID)
	}
}
