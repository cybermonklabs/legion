package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

func TestPrivateDependencyFramesRequireTheirTargetProjectAndExactPayload(t *testing.T) {
	t.Parallel()
	const subject = "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"
	wake, err := json.Marshal(report.NewTaskDependencyWake(71, "BB-1", "BB"))
	if err != nil {
		t.Fatal(err)
	}
	base := contracts.Envelope{EventID: "dispatch-71", Source: "dispatch", SourceEventID: "71", TraceID: "dispatch-71",
		Topic: subject, DedupeKey: "dispatch-71:dependency:BB-1", Payload: string(wake)}
	for _, row := range []struct {
		name     string
		projects []string
		alter    func(*contracts.Envelope)
		pass     bool
	}{
		{name: "target authorized", projects: []string{"BB"}, pass: true},
		{name: "public project reader", projects: []string{"AA"}},
		{name: "empty scope"},
		{name: "wrong target", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.Payload = strings.ReplaceAll(item.Payload, "BB-1", "AA-1") }},
		{name: "source field added", projects: []string{"BB"}, alter: func(item *contracts.Envelope) {
			item.Payload = strings.TrimSuffix(item.Payload, "}") + `,"source_issue":"AA-1"}`
		}},
		{name: "fields left out", projects: []string{"BB"}, alter: func(item *contracts.Envelope) {
			item.Payload = `{"id":71,"issue_key":"BB-1","project":"BB","type":"workflow.task.dependency_changed"}`
		}},
		{name: "wrong receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.EventID = "dispatch-72" }},
		{name: "wrong trace receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.TraceID = "dispatch-72" }},
		{name: "wrong source receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.SourceEventID = "72" }},
		{name: "wrong dedupe receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.DedupeKey = "dispatch-72:dependency:BB-1" }},
		{name: "duplicate project", projects: []string{"BB"}, alter: func(item *contracts.Envelope) {
			item.Payload = strings.TrimSuffix(item.Payload, "}") + `,"project":"BB"}`
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := base
			if row.alter != nil {
				row.alter(&item)
			}
			body, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			scope := copyScopeOf("reader", subject, subject, body)
			verdict := edgeFrameVerdict(nil, row.projects, scope)
			if (verdict.action == framePass) != row.pass {
				t.Fatalf("edge private wake action = %d (%s), want pass %t", verdict.action, verdict.reason, row.pass)
			}
		})
	}
	rig := newPrivateRig(t)
	for _, project := range []string{"AA", "BB"} {
		id := "ses_private_wake_" + project
		if err := rig.deps.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", Projects: []string{project}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		verdict := (&sessionRelays{sessions: rig.deps.sessions}).privateWithholds(id, bus.SessionMessage{Subject: subject, Data: body})
		if (verdict.action == framePass) != (project == "BB") {
			t.Fatalf("shared listener delivered private wake to %s with action %d", project, verdict.action)
		}
	}
}

func TestPrivateIssueFramesRequireTheirStoredProjectOnTheProjectSubject(t *testing.T) {
	t.Parallel()
	const payload = `{"id":71,"issue_key":"BB-1","project":"BB","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	const subject = "private.BB.notifications.dispatch.issue.BB.BB-1.comment.created"
	for _, row := range []struct {
		name     string
		subject  string
		projects []string
		payload  string
		pass     bool
	}{
		{"authorized reader", subject, []string{"BB"}, payload, true},
		{"subject without the project", "private.BB.notifications.dispatch.issue.BB-1.comment.created", []string{"BB"}, payload, false},
		{"public reader", subject, []string{"AA"}, payload, false},
		{"mismatched payload project", subject, []string{"BB"}, strings.Replace(payload, `"project":"BB"`, `"project":"AA"`, 1), false},
		{"mismatched payload issue", subject, []string{"BB"}, strings.Replace(payload, `"issue_key":"BB-1"`, `"issue_key":"BB-2"`, 1), false},
		{"mismatched payload type", subject, []string{"BB"}, strings.Replace(payload, "comment.created", "comment.updated", 1), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := contracts.Envelope{EventID: "dispatch-71", Source: "dispatch", SourceEventID: "71",
				Topic: row.subject, DedupeKey: "dispatch-71", TraceID: "dispatch-71", Payload: row.payload}
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			verdict := edgeFrameVerdict(nil, row.projects, copyScopeOf("reader", row.subject, row.subject, data))
			if (verdict.action == framePass) != row.pass {
				t.Fatalf("private issue verdict = %d (%s), want pass %t", verdict.action, verdict.reason, row.pass)
			}
		})
	}
}

func TestPrivateProjectAndDocumentFramesReachTheirProjectsReadersAlone(t *testing.T) {
	t.Parallel()
	const document = `{"id":72,"issue_key":null,"artifact_id":"a-1","project":"BB","seq":4,"type":"artifact.version","actor":{"kind":"user","id":"alice"},"notify":true,"payload":{"artifact_id":"a-1"}}`
	const project = `{"id":73,"issue_key":null,"artifact_id":null,"project":"BB","seq":5,"type":"project.updated","actor":{"kind":"user","id":"alice"},"notify":false,"payload":{"key":"BB"}}`
	const issue = `{"id":74,"issue_key":"BB-1","project":"BB","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	const documentSubject = "private.BB.notifications.dispatch.document.BB.design.artifact.version"
	const projectSubject = "private.BB.notifications.dispatch.project.BB.project.updated"
	const issueSubject = "private.BB.notifications.dispatch.issue.BB.BB-1.comment.created"
	rig := newPrivateRig(t)
	for _, key := range []string{"AA", "BB"} {
		if err := rig.deps.sessions.Put("ses_private_event_"+key, session.SessionEntry{MachineID: "test-machine", Projects: []string{key}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for id, entry := range map[string]session.SessionEntry{
		"ses_private_event_old_check": {MachineID: "test-machine", Projects: []string{"BB"}, BrokerToken: true, ProjectsCheckedAt: now.Add(-mailProjectCheckLifetime).UnixMilli()},
		"ses_private_event_no_check":  {MachineID: "test-machine", Projects: []string{"BB"}, BrokerToken: true},
		"ses_private_event_no_token":  {MachineID: "test-machine"},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name, subject, payload string
		reads                  bool
	}{
		{"a document event", documentSubject, document, true},
		{"a project event", projectSubject, project, true},
		{"an issue event", issueSubject, issue, true},
		{"a document event of another project", documentSubject, strings.Replace(document, `"project":"BB"`, `"project":"AA"`, 1), false},
		{"a document event of another type", documentSubject, strings.Replace(document, `"type":"artifact.version"`, `"type":"artifact.approved"`, 1), false},
		{"a document event that names no document", documentSubject, strings.Replace(document, `"artifact_id":"a-1","project"`, `"artifact_id":null,"project"`, 1), false},
		{"a project event on a document's subject", "private.BB.notifications.dispatch.document.BB.design.project.updated", project, false},
		{"a document event on the project's subject", "private.BB.notifications.dispatch.project.BB.artifact.version", document, false},
		{"an issue event on the project's subject", "private.BB.notifications.dispatch.project.BB.comment.created", issue, false},
		{"a project event under another project's wrapper", "private.BB.notifications.dispatch.project.AA.project.updated", strings.ReplaceAll(project, `"BB"`, `"AA"`), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			data, err := json.Marshal(contracts.Envelope{EventID: "dispatch-7", Source: "dispatch", SourceEventID: "7",
				Topic: row.subject, DedupeKey: "dispatch-7", TraceID: "dispatch-7", Payload: row.payload})
			if err != nil {
				t.Fatal(err)
			}
			for _, reader := range []string{"AA", "BB"} {
				want := row.reads && reader == "BB"
				edge := edgeFrameVerdict(nil, []string{reader}, copyScopeOf("reader", row.subject, row.subject, data))
				if (edge.action == framePass) != want {
					t.Errorf("the edge's verdict for a reader of %s = %d (%s), want pass %t", reader, edge.action, edge.reason, want)
				}
				shared := (&sessionRelays{sessions: rig.deps.sessions}).privateWithholds("ses_private_event_"+reader,
					bus.SessionMessage{Subject: row.subject, Data: data})
				if (shared.action == framePass) != want {
					t.Errorf("the listener's verdict for a session of %s = %d (%s), want pass %t", reader, shared.action, shared.reason, want)
				}
			}
			for id, unchecked := range map[string]frameAction{
				"ses_private_event_old_check": frameGiveBack,
				"ses_private_event_no_check":  frameGiveBack,
				"ses_private_event_no_token":  frameDrop,
			} {
				want := unchecked
				if !row.reads {
					want = frameDrop
				}
				shared := (&sessionRelays{sessions: rig.deps.sessions}).privateWithholds(id, bus.SessionMessage{Subject: row.subject, Data: data})
				if shared.action != want {
					t.Errorf("the listener's verdict for %s = %d (%s), want %d", id, shared.action, shared.reason, want)
				}
			}
		})
	}
}

func TestAPrivateEventsSecondIssueMustBeOneItsReaderMaySee(t *testing.T) {
	t.Parallel()
	const reader = "ses_private_second_issue"
	rules := newRulesBothWays(t, reader)
	for _, kind := range []string{"child.added", "child.removed", "child.status", "result.recorded", "result.retracted"} {
		for _, row := range []struct {
			name, issue, second string
			projects            []string
			edge, otherPrivate  frameVerdict
			unread              frameVerdict
		}{
			{"of its own project", "PRIV-1", "PRIV-2", []string{"PRIV"}, framePasses(), framePasses(), framePasses()},
			{"of a project the reader does not hold", "PRIV-1", "PUB-2", []string{"PRIV"},
				frameDrops(withheldProjectNotHeld), frameDrops(withheldPrivateProject), frameGivesBack()},
			{"of a second project that the edge's admission names", "PRIV-1", "PUB-2", []string{"PRIV", "PUB"},
				framePasses(), frameDrops(withheldPrivateProject), frameGivesBack()},
			{"on an issue with another project's key", "PUB-1", "PRIV-2", []string{"PRIV"},
				frameDrops(withheldDispatchProjectUnread), frameDrops(withheldDispatchProjectUnread), frameDrops(withheldDispatchProjectUnread)},
		} {
			t.Run(kind+" "+row.name, func(t *testing.T) {
				subject := contracts.PrivateSubject("PRIV", contracts.DispatchIssueSubject("PRIV", row.issue, kind))
				event := issueEvent("PRIV", kind, map[string]string{contracts.DispatchSecondIssueField(kind): row.second})
				event.IssueKey = &row.issue
				data := routed(t, event, subject, "")
				for _, message := range []bus.SessionMessage{{Subject: subject, Data: data}, forwardedFrom(subject, reader, data)} {
					judged := map[string][2]frameVerdict{"the edge": {rules.message(t, nil, row.projects, message), row.edge}}
					for name, list := range map[string]*privateProjects{
						"both projects private": listedCopy("PRIV", "PUB"), "no list read": newPrivateProjects(nil, logging.New("test")),
					} {
						want := row.otherPrivate
						if name == "no list read" {
							want = row.unread
						}
						judged[name] = [2]frameVerdict{(&sessionRelays{sessions: rules.sessions, private: list}).privateWithholds(reader, message), want}
					}
					for name, verdict := range judged {
						if verdict[0].action != verdict[1].action || verdict[0].reason != verdict[1].reason {
							t.Errorf("%s, on %s: action %d (%q), want %d (%q)", name, message.Subject,
								verdict[0].action, verdict[0].reason, verdict[1].action, verdict[1].reason)
						}
					}
				}
			})
		}
	}
}

// TestARecordOfAPrivateProjectReachesItsControllerOnItsPublicTopicAlone publishes one record on its
// private subject, which the stream drops as a repeat where it holds the record's public copy.
func TestARecordOfAPrivateProjectReachesItsControllerOnItsPublicTopicAlone(t *testing.T) {
	t.Parallel()
	const (
		controller = "ses_record_controller"
		outsider   = "ses_record_outsider"
		public     = "notifications.dispatch.record.BB.BB-1.step.recorded"
		private    = "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded"
	)
	for _, row := range []struct {
		name         string
		publicStored bool
		withheld     int64
	}{
		{"still queued when the project turns private", false, 1},
		{"stored in public with a lost answer", true, -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			reader, stranger := startSessionStandIn(t, rig.url, controller, answerDone), startSessionStandIn(t, rig.url, outsider, answerDone)
			requireStatus(t, rig.subscribe(t, rig.namedToken(controller, "BB"), controller, "notifications.dispatch.record.BB.BB-1.>", issueWild), http.StatusOK, "the controller's registration")
			requireStatus(t, rig.subscribe(t, rig.namedToken(outsider, "AA"), outsider, "notifications.dispatch.record.>", issueWild), http.StatusOK, "the other project's registration")
			item := contracts.Envelope{EventID: "dispatch-71", Source: "dispatch", SourceEventID: "71", TraceID: "dispatch-71", DedupeKey: "dispatch-71",
				Payload: `{"id":71,"issue_key":"BB-1","project":"BB","seq":0,"type":"step.recorded","quiet":true,"actor":{"kind":"session","id":"legion-daemon:B"},"payload":{"id":"node-1","issue":"BB-1","changed":["result"]}}`}
			store := func(subject string) {
				t.Helper()
				item.Topic = subject
				if err := rig.harness.client.PublishStoredAs(t.Context(), subject, item, bus.StoredMsgID(item)); err != nil {
					t.Fatalf("store the record on %s: %v", subject, err)
				}
			}
			receive := func(standIn *sessionStandIn, subject string) {
				t.Helper()
				frame := receiveFrames(t, standIn, 1)[0]
				if got := frame.msg.Header.Get(bus.RelayHeaderSubject); got != subject || frame.item.EventID != item.EventID || frame.item.DedupeKey != item.DedupeKey {
					t.Fatalf("the session received event %s (%s) of %s, want the record's event %s on %s", frame.item.EventID, frame.item.DedupeKey, got, item.EventID, subject)
				}
			}
			if row.publicStored {
				store(public)
				receive(reader, public)
				receive(stranger, public)
			}
			rig.makePrivate(t, "BB")
			store(private)
			marker, _ := rig.storeEvent(t, infraEvent)
			if !row.publicStored {
				receive(reader, private)
			}
			reader.noneBefore(t, marker)
			stranger.noneBefore(t, marker)
			if got := rig.withheld(t, withheldPrivateProject); got != row.withheld {
				t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want %d: the other project's session where the private copy is stored, and no series where it is not",
					withheldPrivateProject, got, row.withheld)
			}
		})
	}
}
