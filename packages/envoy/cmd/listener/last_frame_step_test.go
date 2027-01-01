package main

import (
	"bytes"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEdgeSocketOfANarrowerTokenJudgesTheEventAsItIsStored(t *testing.T) {
	t.Parallel()
	const reader = "ses_two_steps"
	projects := []string{"INFRA", "PRIV"}
	grant, err := newEdgeGrant("test-machine", projects, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	rig := newEdgeRigServingOn(t, projects, newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, grant))
	startSessionStandIn(t, rig.url, reader, answerDone)
	wide := rig.personToken(reader, "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, wide, reader, "notifications.dispatch.issue.INFRA.>"), http.StatusOK, "the registration of both projects")
	socket := socketOver(t, rig.relayRig, reader, []string{"INFRA"})
	socket.caller, socket.wake = &relayCaller{}, make(chan struct{}, 1)
	socket.sockets.pendingMsgs, socket.sockets.pendingBytes = 8, 1<<20
	socket.sockets.budget, socket.sockets.callerBudget = 1<<20, 1<<20
	relayed := forwardToSocket(t, rig.relayRig, reader, socket)

	referenceSubject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created")
	references := dispatchEventFrame(t, "INFRA", "comment.created", map[string]any{
		"id": commentID, "body": "Two files", "references_changed_truncated_projects": map[string]map[string]int{"ask": {"PRIV": 101}},
		"references_changed": []contracts.DispatchReference{
			{Kind: "ask", ID: "ask-of-infra", Project: new("INFRA")}, {Kind: "artifact", ID: "file-of-priv", Project: new("PRIV")},
		},
	}, referenceSubject, "")
	stateSubject, state := checkStateFrame(t, []contracts.DispatchCheckResultSource{{Project: "INFRA", Role: "tester"}, {Project: "PRIV", Role: "reviewer"}})
	noticeSubject, ofBoth := undeliveredFrame(t, "INFRA", "INFRA", "PRIV")
	_, ofInfra := undeliveredFrame(t, "INFRA", "INFRA")
	for _, step := range []struct {
		name, subject  string
		stored         []byte
		field          string
		passes         bool
		shows, conceal string
	}{
		{"a comment that names items of both projects", referenceSubject, references, `project`, true, "ask-of-infra", "file-of-priv"},
		{"a check's state that both projects decide", stateSubject, state, contracts.CheckResultSourcesField, true, "r-seen", "r-other"},
		{"a notice of an event of both projects", noticeSubject, ofBoth, contracts.UndeliveredProjectsField, false, "", ""},
		{"a notice of an event of the socket's project", noticeSubject, ofInfra, contracts.UndeliveredProjectsField, true, "role.undelivered", "PRIV"},
	} {
		if _, err := rig.harness.client.JS().Publish(step.subject, step.stored); err != nil {
			t.Fatal(err)
		}
		between := testwait.Receive(t, step.name+" to leave the relay", relayed)
		if _, probe := between.Header[bus.ConnectionProbeHeader]; probe {
			between = testwait.Receive(t, step.name+" to leave the relay after its probe", relayed)
		}
		if !relayReceiptOf(between.Reply, reader) {
			t.Fatalf("%s: the relay asks for its answer on %q, which the socket refuses", step.name, between.Reply)
		}
		if !bytes.Contains(between.Data, []byte(step.field)) {
			t.Errorf("%s: the relay took %s out before the socket judged the event: %s", step.name, step.field, between.Data)
		}
		socket.queueMu.Lock()
		sent := slices.Clone(socket.queue)
		socket.queue = nil
		socket.queueMu.Unlock()
		if len(sent) != map[bool]int{true: 1}[step.passes] {
			t.Fatalf("%s: the socket passes %d frames, want it to pass: %t", step.name, len(sent), step.passes)
		}
		for _, frame := range sent {
			for _, hidden := range []string{step.conceal, contracts.CheckResultSourcesField, contracts.UndeliveredProjectsField, "references_changed_truncated_projects"} {
				if hidden != "" && bytes.Contains(frame.msg.Data, []byte(hidden)) {
					t.Errorf("%s: the session gets %s: %s", step.name, hidden, frame.msg.Data)
				}
			}
			if !bytes.Contains(frame.msg.Data, []byte(step.shows)) {
				t.Errorf("%s: the session does not get %s: %s", step.name, step.shows, frame.msg.Data)
			}
		}
	}
}

func TestNoSessionGetsACopyWhoseListOfProtectingProjectsCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created")
	readable := dispatchEventFrame(t, "INFRA", "comment.created", map[string]any{"body": "readable"}, subject, "")
	for list, want := range map[string]frameVerdict{`["INFRA"]`: framePasses(), `{"projects":["INFRA"]}`: frameDrops(withheldFrameUnread)} {
		msg := bus.SessionMessage{Subject: subject, Data: protectedBy(t, readable, list)}
		for name, relays := range map[string]*sessionRelays{
			"no project is private":              {sessions: rig.deps.sessions, private: listedCopy()},
			"a listener that reads no such list": {sessions: rig.deps.sessions},
		} {
			live := lastFrameStep(relays.privateWithholds(payloadSession, msg), msg.Data, true, payloadSession, rig.harness.config.logger)
			if live.action != want.action || live.reason != want.reason {
				t.Errorf("%s: the copy with the list %s is judged {action %d, reason %q}, want {action %d, reason %q}", name, list, live.action, live.reason, want.action, want.reason)
			}
			facts := relays.expiryCheckedAccessFacts(payloadSession, subject, checkedStoredFrame(t, subject, msg.Data))
			if recorded := relays.expiryVerdict(payloadSession, facts); recorded.action != want.action || recorded.reason != want.reason {
				t.Errorf("%s: the record of the copy with the list %s is judged {action %d, reason %q}, want {action %d, reason %q}", name, list, recorded.action, recorded.reason, want.action, want.reason)
			}
		}
		if handed := listedCopy().handOffVerdict(messageScope(payloadSession, msg)); handed.action != want.action || handed.reason != want.reason {
			t.Errorf("a daemon gets the copy with the list %s {action %d, reason %q}, want {action %d, reason %q}", list, handed.action, handed.reason, want.action, want.reason)
		}
	}
}

func TestACutThatFailsCostsThatEventAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created")
	data := dispatchComment(t, "INFRA", "readable", subject, "")
	failing := frameprojects.Reader{Sees: func(string) bool { return true }, SeesUnplaced: func() bool { panic("a shape that nobody expected") }}
	stored := dispatchEventFrame(t, "INFRA", "comment.created", map[string]any{"body": "readable", "ask_sessions": []string{"ses_other"}}, subject, "")
	verdict := lastFrameStep(cutFrame(frameprojects.Read(stored), failing), stored, true, payloadSession, rig.harness.config.logger)
	if verdict.action != frameDrop || verdict.reason != withheldFrameUnread {
		t.Errorf("the event whose cut fails: action %d (%q), want it withheld as unread", verdict.action, verdict.reason)
	}
	const line = "listener: the code that cuts a Dispatch event for its reader failed, so the session does not get the event"
	if lines := linesIn(rig.harness.logs.String(), line, map[string]any{"level": "ERROR", "session_id": payloadSession, "event_id": "41", "event_type": "comment.created"}); len(lines) != 1 {
		t.Errorf("the listener logged %v of the failure, want one line with the event's id and type", lines)
	}
	worded := bytes.Replace(stored, []byte(`\"id\":41`), []byte(`\"id\":{\"text\":\"`+logTextWords+`\"}`), 1)
	worded = bytes.Replace(worded, []byte(`\"type\":\"comment.created\"`), []byte(`\"type\":\"`+logTextWords+`\"`), 1)
	lastFrameStep(cutFrame(frameprojects.Read(worded), failing), worded, true, payloadSession, rig.harness.config.logger)
	if lines := linesIn(rig.harness.logs.String(), line, map[string]any{"level": "ERROR", "session_id": payloadSession, "event_id": "not-a-number", "event_type": "not-a-known-type"}); len(lines) != 1 {
		t.Errorf("the listener logged %v of the failure of an event with text for its id and its type, want one line that names neither", lines)
	}
	if next := lastFrameStep(cutFrame(frameprojects.Read(data), failing), data, true, payloadSession, rig.harness.config.logger); next.action != framePass {
		t.Errorf("the next event: action %d (%q), want it passed", next.action, next.reason)
	}
}
