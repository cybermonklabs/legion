package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// withheldPayloadMark is written into every withheld frame's payload, so a log line that held any
// of the payload's bytes would hold it.
const withheldPayloadMark = "WITHHELD-PAYLOAD-MARK"

// withheldFrameCase is one frame the relay withholds from a session held to PRIV on its own agent
// subject, and the reason it is withheld for.
type withheldFrameCase struct {
	name   string
	data   []byte
	reason string
}

// withheldFrameCases is a Dispatch frame of another project (rule 1), a Dispatch frame the rule
// cannot place in a project (rule 1's second reason), and a role-marked frame whose role mark is
// another project's (the role-mark rule), each carrying withheldPayloadMark in its payload.
func withheldFrameCases(t *testing.T) []withheldFrameCase {
	t.Helper()
	own := contracts.LegacyAgentSubject(payloadSession)
	pubEvent := routed(t, issueEvent("PUB", "comment.created", comment("PUB-1", withheldPayloadMark+" PUB's comment")), own, "")
	unplaced := []byte(payloadJSON(t, contracts.Envelope{EventID: "dispatch-45", Source: "dispatch", Topic: own, DedupeKey: "dispatch-45",
		Payload: `{"type":"comment.created","actor":{"kind":"user","id":"alice"},"issue_key":null,"payload":{"body":"` + withheldPayloadMark + `"}}`}))
	roleMarked := []byte(payloadJSON(t, contracts.Envelope{EventID: "agent-46", Source: "agent", Topic: own, DedupeKey: "agent.ses_v.k46",
		Role: "legion-pub-pub-1-tester", Payload: withheldPayloadMark + " PUB's role message"}))
	return []withheldFrameCase{
		{"a Dispatch frame of another project", pubEvent, withheldProjectNotHeld},
		{"a Dispatch frame the rule cannot place in a project", unplaced, withheldDispatchProjectUnread},
		{"a frame carrying another project's role mark", roleMarked, withheldProjectNotHeld},
	}
}

// nakAcker is a pulled message's answers whose NakWithDelay ends with err.
type nakAcker struct{ err error }

func (nakAcker) Ack() error                         { return nil }
func (nakAcker) InProgress() error                  { return nil }
func (a nakAcker) NakWithDelay(time.Duration) error { return a.err }

// requireWithheldLine fails the test unless logged holds exactly one line at INFO whose message
// begins with message, naming session, subject and reason, and unless no line of logged holds
// withheldPayloadMark: a withheld frame is logged with its subject and reason and none of its
// content.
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

// TestAWithheldFrameIsLoggedWithItsSubjectAndReason holds rule 4's trace for a held session: a
// frame the relay withholds from a session held to PRIV (a limited member's, limitedFrameVerdict)
// is acknowledged undelivered and logged with the session, its subject and the reason, and none of
// its payload, so a send withheld there leaves a trace the operator can find. The frames are a
// Dispatch frame of another project, a Dispatch frame the rule cannot place in a project, and a
// frame carrying another project's role mark, each with a mark in its payload; the control is a
// Dispatch frame of the held project, which passes, unlogged.
func TestAWithheldFrameIsLoggedWithItsSubjectAndReason(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	control := routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", withheldPayloadMark+" PRIV's comment")), own, "")
	held := limitation{state: limitLimited, projects: []string{"PRIV"}, current: true}

	for _, tc := range withheldFrameCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			logs := &cmdtest.LockedBuffer{}
			m := &sessionRelays{delivery: allPublicSessionDelivery(), logger: logging.NewWithWriter("test", logs)}
			if verdict := m.edgeWithholds(payloadSession, true, held, bus.SessionMessage{Subject: own, Data: control, SessionAcker: nakAcker{}}); verdict != framePasses() {
				t.Fatalf("UNKNOWN: the control frame of the held project = {action %d, reason %q}, want a pass", verdict.action, verdict.reason)
			}
			msg := bus.SessionMessage{Subject: own, Data: tc.data, SessionAcker: nakAcker{}}
			verdict := m.edgeWithholds(payloadSession, true, held, msg)
			if verdict.action != frameDrop || verdict.reason != tc.reason {
				t.Fatalf("UNKNOWN: edgeWithholds = {action %d, reason %q}, want a drop under %s", verdict.action, verdict.reason, tc.reason)
			}
			m.acknowledgeWithheld(payloadSession, msg, verdict.reason)

			requireWithheldLine(t, logs.String(), "listener withheld a frame from a limited member's session", own, tc.reason)
		})
	}
}
