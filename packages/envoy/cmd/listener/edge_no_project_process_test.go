package main

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRealEdgeProcessesKeepNoProjectDeliverySessionBound(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	file, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	_, hashErr := io.Copy(digest, file)
	closeErr := file.Close()
	if hashErr != nil || closeErr != nil {
		t.Fatalf("hash the listener executable: read %v, close %v", hashErr, closeErr)
	}
	t.Logf("envoy-listener executable=%s sha256=%x executable_overlay=%q", binary, digest.Sum(nil), os.Getenv("ENVOY_TEST_GO_OVERLAY"))

	uri := testnats.URL(t)
	shared := startListenerProcess(t, binary, uri, "no-project-shared")
	shared.waitHealthy(t)
	shared.Terminate(t)
	shared.WaitExit(t, "SIGTERM after provisioning the stream and buckets")
	broker := ciphertokentest.NewStubBroker(t)
	owner := startEdgeListenerProcess(t, binary, uri, "no-project-owner", "PRIV,SECOND", broker.Server.URL, edgeAccountToken)
	replica := startEdgeListenerProcess(t, binary, uri, "no-project-socket", "PRIV,SECOND", broker.Server.URL, edgeAccountToken)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("shared listener output:\n%s\nconsumer owner output:\n%s\nsocket replica output:\n%s", shared.Output.String(), owner.Output.String(), replica.Output.String())
		}
	})
	owner.waitHealthy(t)
	replica.waitHealthy(t)
	t.Logf("real listener processes: shared pid=%d, consumer owner pid=%d, socket replica pid=%d; HTTP registration is the control plane, delivery is NATS consumer relay or WebSocket relay", shared.Cmd.Process.Pid, owner.Cmd.Process.Pid, replica.Cmd.Process.Pid)

	run := id.New()
	a, b := "ses_process_no_project_a_"+run, "ses_process_no_project_b_"+run
	own, other := contracts.AgentSubject(contracts.NoProject, a), contracts.AgentSubject(contracts.NoProject, b)
	callerA, callerB := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
	token := func(caller *ciphertokentest.Caller, session, name, scope string, projects ...string) string {
		value := name + "-" + run
		answer := relaySocketAnswer(session, caller.JKT(), time.Hour, projects...)
		answer.ProjectScope = scope
		broker.Says(value, answer)
		return value
	}
	zero := token(callerA, a, "a-zero-projects", ciphertoken.ProjectScopePerson)
	named := token(callerA, a, "a-private-named", ciphertoken.ProjectScopeNamed, "PRIV")
	private := token(callerA, a, "a-private-person", ciphertoken.ProjectScopePerson, "PRIV")
	several := token(callerA, a, "a-several-projects", ciphertoken.ProjectScopePerson, "PRIV", "SECOND")
	second := token(callerB, b, "b-second-named", ciphertoken.ProjectScopeNamed, "SECOND")
	const privTopic = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const secondTopic = "notifications.dispatch.issue.SECOND.SECOND-1.comment.created"

	register := func(t *testing.T, caller *ciphertokentest.Caller, credential, session string, topics ...string) {
		t.Helper()
		status, body := edgeProcessCall(t, caller, owner, credential, http.MethodPost, "/v1/interests/subscribe", consumerRegistrationIn(t, session, "process-epoch", "/work/no-project", topics...))
		var answer listenerwire.SubscribeResponse
		if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || answer.Delivery == nil || answer.Delivery.Mode != "consumer" || answer.Delivery.Subject != bus.DeliverSubject(session) || len(answer.Warnings) != 0 {
			t.Fatalf("registration of %s following %v: status %d %s, want consumer delivery without warnings", session, topics, status, body)
		}
	}
	refuse := func(t *testing.T, caller *ciphertokentest.Caller, credential, session, reason string, topics ...string) {
		t.Helper()
		status, body := edgeProcessCall(t, caller, owner, credential, http.MethodPost, "/v1/interests/subscribe", consumerRegistrationIn(t, session, "process-epoch", "/work/no-project", topics...))
		var answer listenerwire.EdgeRefusal
		if status != http.StatusForbidden || json.Unmarshal([]byte(body), &answer) != nil || answer.Reason != reason || reason == "topic_not_in_project" && !slices.Equal(answer.Refused, topics) {
			t.Fatalf("registration authority for %s following %v: status %d %s, want 403 %s", session, topics, status, body, reason)
		}
	}

	t.Run("registration", func(t *testing.T) {
		refuse(t, callerA, zero, a, "token_not_admitted", own)
		register(t, callerB, second, b, other, secondTopic)
		for _, credential := range []string{named, private, several} {
			register(t, callerA, credential, a, own, privTopic)
			refuse(t, callerA, credential, a, "topic_not_in_project", other)
		}
		refuse(t, callerA, private, a, "topic_not_in_project", secondTopic)
		refuse(t, callerA, private, a, "topic_not_in_project", contracts.AgentSubject("SECOND", a))
		refuse(t, callerB, second, b, "topic_not_in_project", privTopic)
		refuse(t, callerA, several, a, "topic_not_in_project", "notifications.dispatch.issue.*.>")
		t.Log("zero-project refusal, canonical own registration with one private or several projects, other-session refusal, and project boundaries observed through signed HTTP")
	})

	t.Run("retained-delivery", func(t *testing.T) {
		standA := startSessionStandIn(t, uri, a, answerDone)
		standB := startSessionStandIn(t, uri, b, answerDone)
		open := func(caller *ciphertokentest.Caller, session, credential string) *relaySocketClient {
			t.Helper()
			origin := "http://127.0.0.1:" + strconv.Itoa(replica.port)
			path := relaySocketPath(session)
			signed := caller.Signed(t, http.MethodGet, origin+path, credential)
			dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)}
			conn, response, err := dialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(origin, "http")+path, signed.Header)
			if err != nil {
				t.Fatalf("open %s's relay socket on the other executable: %v (%s)", session, err, describeUpgrade(response))
			}
			client := startRelaySocketClient(t, conn)
			client.sub(1, bus.DeliverSubject(session))
			client.ping()
			testwait.Receive(t, "the socket replica to hold "+session+"'s subscription", client.pongs)
			return client
		}
		socketA, socketB := open(callerA, a, private), open(callerB, b, second)
		// The automatic own-agent filter lets delivery controls reach frame filtering even when
		// the explicit NoProject registration above is refused by the changed executable.
		register(t, callerA, several, a, privTopic, secondTopic)
		register(t, callerB, second, b, secondTopic)
		publisher := connectPublisher(t, uri)
		consumers := observeConsumers(t, uri)
		stored := func(subject, topic, role, summary string) contracts.Envelope {
			t.Helper()
			item := newEnvelope("agent", topic, summary)
			item.Role = role
			if _, err := publisher.PublishStoredAck(testwait.Context(t), subject, item, item.DedupeKey); err != nil {
				t.Fatalf("retain %s on %s: %v", item.EventID, subject, err)
			}
			return item
		}
		takeSocket := func(client *relaySocketClient, session string, want contracts.Envelope) {
			t.Helper()
			frame := client.next(listenerWaitBound(t))
			var got contracts.Envelope
			if frame.Op != "msg" || frame.Subject != bus.DeliverSubject(session) || frame.sid(t) != 1 || json.Unmarshal(frame.data(t), &got) != nil || got.EventID != want.EventID || got.Topic != want.Topic || got.Role != want.Role || got.PayloadSummary != want.PayloadSummary {
				t.Fatalf("WebSocket relay to %s sent %s, want retained event %s on %s with role %q", session, frame.raw, want.EventID, want.Topic, want.Role)
			}
			client.pub(frame.Reply, relayReplyReceived)
			client.pub(frame.Reply, relayReplyDone)
		}
		firstA := stored(contracts.LegacyAgentSubject(a), contracts.LegacyAgentSubject(a), "", "A relay ready")
		firstB := stored(contracts.LegacyAgentSubject(b), contracts.LegacyAgentSubject(b), "", "B relay ready")
		readyA, readyB := standA.noneBefore(t, firstA), standB.noneBefore(t, firstB)
		takeSocket(socketA, a, firstA)
		takeSocket(socketB, b, firstB)
		awaitAcked(t, consumers, a, readyA.seq)
		awaitAcked(t, consumers, b, readyB.seq)

		// Altering the live filters after the first delivery makes the executable, not the
		// consumer's private-subject filter, prove that another session's message is withheld.
		for session, subjects := range map[string][]string{a: {other}, b: {own, privTopic}} {
			name := fixedConsumerName(t, session)
			info, err := publisher.JS().ConsumerInfo(bus.Stream, name)
			if err != nil {
				t.Fatalf("read %s's consumer: %v", session, err)
			}
			config := info.Config
			if config.FilterSubject != "" {
				config.FilterSubjects = []string{config.FilterSubject}
				config.FilterSubject = ""
			}
			config.FilterSubjects = append(config.FilterSubjects, subjects...)
			if _, err := publisher.JS().UpdateConsumer(bus.Stream, &config); err != nil {
				t.Fatalf("add foreign subjects to %s's live consumer: %v", session, err)
			}
		}

		direct := stored(own, own, "", "retained own no-project event")
		marked := stored(own, own, "PRIV.legion-priv-reviewer", "role-marked own no-project event")
		copied := stored(own, contracts.AgentSubject(contracts.NoProject, "ses_previous_"+run), "PRIV.legion-priv-reviewer", "role-marked copy with the previous holder's topic")
		forB := stored(other, other, "", "B's own no-project event")
		priv := stored(privTopic, privTopic, "", "private-project event")
		secondEvent := stored(secondTopic, secondTopic, "", "second-project event")
		markerA := stored(contracts.LegacyAgentSubject(a), contracts.LegacyAgentSubject(a), "", "end of A's deliveries")
		markerB := stored(contracts.LegacyAgentSubject(b), contracts.LegacyAgentSubject(b), "", "end of B's deliveries")

		for _, want := range []contracts.Envelope{direct, marked, copied, priv, secondEvent, markerA} {
			frame := testwait.Receive(t, "A's NATS consumer relay event "+want.EventID, standA.frames)
			if got := frame.item; got.EventID != want.EventID || got.Topic != want.Topic || got.Role != want.Role || got.PayloadSummary != want.PayloadSummary {
				t.Fatalf("NATS consumer relay to A delivered %s on %s with role %q, want %s (%s) on %s with role %q", got.EventID, got.Topic, got.Role, want.EventID, want.PayloadSummary, want.Topic, want.Role)
			}
		}
		for _, want := range []contracts.Envelope{forB, secondEvent, markerB} {
			standB.noneBefore(t, want)
		}
		for _, want := range []contracts.Envelope{direct, marked, copied, priv, markerA} {
			takeSocket(socketA, a, want)
		}
		for _, want := range []contracts.Envelope{forB, secondEvent, markerB} {
			takeSocket(socketB, b, want)
		}
		// Once both markers are acknowledged, no unacknowledged earlier frame can be replayed
		// after the ordered checks. No registration or relay move follows the filter changes.
		nameA, nameB := fixedConsumerName(t, a), fixedConsumerName(t, b)
		testwait.Until(t, "both real-process relays to acknowledge their final markers", func() (bool, bool) {
			infoA, errA := publisher.JS().ConsumerInfo(bus.Stream, nameA)
			infoB, errB := publisher.JS().ConsumerInfo(bus.Stream, nameB)
			acked := errA == nil && errB == nil && infoA.NumAckPending == 0 && infoB.NumAckPending == 0 && infoA.NumPending == 0 && infoB.NumPending == 0
			return acked, acked
		})
		t.Log("retained NoProject direct, role-marked own, and previous-holder copy delivered only to A through both executables; B received only its own and SECOND events; A's PRIV-only socket withheld SECOND while A's several-project NATS relay delivered it")
	})
}
