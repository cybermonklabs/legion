package main

import (
	"cmp"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	natsgo "github.com/nats-io/nats.go"
)

const withheldPayloadMark = "WITHHELD-PAYLOAD-MARK"

type withheldFrameCase struct {
	name   string
	stored string
	data   []byte
	reason string
}

func withheldFrameCases(t *testing.T) []withheldFrameCase {
	t.Helper()
	own := contracts.LegacyAgentSubject(payloadSession)
	pubEvent := markedDispatchFrame(t, "withheld log: PUB's comment")
	unplaced := []byte(payloadJSON(t, contracts.Envelope{EventID: "dispatch-45", Source: "dispatch", Topic: own, DedupeKey: "dispatch-45",
		Payload: `{"type":"comment.created","actor":{"kind":"user","id":"alice"},"issue_key":null,"payload":{"body":"` + withheldPayloadMark + `"}}`}))
	roleMarked := []byte(payloadJSON(t, contracts.Envelope{EventID: "agent-46", Source: "agent", Topic: own, DedupeKey: "agent.ses_v.k46",
		Role: "legion-pub-pub-1-tester", Payload: withheldPayloadMark + " PUB's role message"}))
	return []withheldFrameCase{
		{name: "a Dispatch frame of another project", data: pubEvent, reason: withheldProjectNotHeld},
		{name: "a Dispatch frame the edge cannot place in a project", data: unplaced, reason: withheldDispatchProjectUnread},
		{name: "a frame carrying another project's role mark", data: roleMarked, reason: withheldProjectNotHeld},
	}
}

func markedDispatchFrame(t *testing.T, name string) []byte {
	t.Helper()
	frame := dispatchFrame(t, name)
	if !strings.Contains(string(frame), withheldPayloadMark) {
		t.Fatalf("%s's frame %q carries no %s", dispatchFramesFile, name, withheldPayloadMark)
	}
	return frame
}
func withheldCount(t *testing.T, met *metrics.Registry, reason string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return max(counterValue(t, recorder.Body.String(), `envoy_edge_github_withheld_total{reason="`+reason+`"}`), 0)
}

func requireWithheldLine(t *testing.T, logged, message, subject, reason string) {
	t.Helper()
	lines := edgeLogLines(logged, "INFO", message)
	if len(lines) != 1 {
		t.Fatalf("logged %d lines %q, want 1:\n%s", len(lines), message, logged)
	}
	if lines[0]["session_id"] != payloadSession || lines[0]["subject"] != subject || lines[0]["reason"] != reason {
		t.Errorf("the line names session %v, subject %v, reason %v; want %s, %s, %s", lines[0]["session_id"], lines[0]["subject"], lines[0]["reason"], payloadSession, subject, reason)
	}
	if strings.Contains(logged, withheldPayloadMark) {
		t.Errorf("the log holds bytes of the withheld frame's payload (%s):\n%s", withheldPayloadMark, logged)
	}
}

func TestAWithheldFrameIsLoggedWithItsSubjectAndReasonAndCounted(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	control := markedDispatchFrame(t, "withheld log: PRIV's comment")

	t.Run("the session relay", func(t *testing.T) {
		for _, tc := range append(withheldFrameCases(t), withheldFrameCase{name: "a copy on another session's form", stored: "notifications.dispatch.agent.PRIV.ses_other", data: control, reason: withheldAnotherSessionForm}) {
			stored := cmp.Or(tc.stored, own)
			t.Run(tc.name, func(t *testing.T) {
				logs, met := &cmdtest.LockedBuffer{}, metrics.New()
				m := &sessionRelays{delivery: &sessionDelivery{}, logger: logging.NewWithWriter("test", logs),
					repositories: newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), []string{"PRIV"},
						newEdgeWithheldCounter(met), logging.NewWithWriter("test", logs))}
				m.delivery.admissions.admitUnstored(payloadSession, []string{"PRIV"})()

				if verdict := m.edgeCheckedWithholds(payloadSession, bus.SessionMessage{Subject: own, Data: control, SessionAcker: nakAcker{}}, checkedStoredFrame(t, own, control)); verdict.action != framePass || verdict.projected != nil {
					t.Fatalf("UNKNOWN: the control frame of the token's project = {action %d, reason %q}, want a pass", verdict.action, verdict.reason)
				}
				msg := bus.SessionMessage{Subject: stored, Data: tc.data, SessionAcker: nakAcker{}}
				frame, _ := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
				verdict := m.edgeCheckedWithholds(payloadSession, msg, frame)
				if verdict.action != frameDrop || verdict.reason != tc.reason {
					t.Fatalf("UNKNOWN: edgeCheckedWithholds = {action %d, reason %q}, want a drop under %s", verdict.action, verdict.reason, tc.reason)
				}
				m.acknowledgeWithheld(payloadSession, "stream-1", msg, verdict)

				requireWithheldLine(t, logs.String(), "edge listener withheld a frame from a session", stored, tc.reason)
				if got := withheldCount(t, met, tc.reason); got != 1 {
					t.Errorf(`envoy_edge_github_withheld_total{reason=%q} = %d, want 1`, tc.reason, got)
				}
			})
		}
	})

	t.Run("the relay socket", func(t *testing.T) {
		_, uri := testnats.Start(t)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect bus: %v", err)
		}
		t.Cleanup(client.Close)
		frame := func(data []byte) *natsgo.Msg {
			return &natsgo.Msg{Subject: "relay." + payloadSession, Reply: bus.RelayReplyPrefix + "m1.n1." + payloadSession + ".t1",
				Header: natsgo.Header{bus.RelayHeaderSubject: []string{own}}, Data: data}
		}
		for _, tc := range withheldFrameCases(t) {
			t.Run(tc.name, func(t *testing.T) {
				logs, met := &cmdtest.LockedBuffer{}, metrics.New()
				socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.NewWithWriter("test", logs)}, session: payloadSession,
					admitted: ciphertoken.Caller{Projects: []string{"PRIV"}},
					repositories: newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), []string{"PRIV"},
						newEdgeWithheldCounter(met), logging.NewWithWriter("test", logs))}

				socket.forward(1, frame(tc.data))

				requireWithheldLine(t, logs.String(), "listener: the relay socket withheld a frame from its session", own, tc.reason)
				if line := edgeLogLines(logs.String(), "INFO", "listener: the relay socket withheld a frame from its session"); len(line) == 1 && line[0]["answer"] != bus.RelayReplyDone {
					t.Errorf("the socket answered %v, want %s: a withheld frame is acknowledged undelivered", line[0]["answer"], bus.RelayReplyDone)
				}
				if got := withheldCount(t, met, tc.reason); got != 1 {
					t.Errorf(`envoy_edge_github_withheld_total{reason=%q} = %d, want 1`, tc.reason, got)
				}
			})
		}
	})
}
