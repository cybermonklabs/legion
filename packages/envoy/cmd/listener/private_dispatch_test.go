package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
		{name: "source field added", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.Payload = strings.TrimSuffix(item.Payload, "}") + `,"source_issue":"AA-1"}` }},
		{name: "another writer", projects: []string{"BB"}, alter: func(item *contracts.Envelope) {
			item.Payload = strings.Replace(item.Payload, "dispatch-task-dependency", "alice", 1)
		}},
		{name: "wrong receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.EventID = "dispatch-72" }},
		{name: "wrong trace receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.TraceID = "dispatch-72" }},
		{name: "wrong source receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.SourceEventID = "72" }},
		{name: "wrong dedupe receipt", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.DedupeKey = "dispatch-72:dependency:BB-1" }},
		{name: "duplicate project", projects: []string{"BB"}, alter: func(item *contracts.Envelope) { item.Payload = strings.TrimSuffix(item.Payload, "}") + `,"project":"BB"}` }},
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
		if err := rig.deps.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", Projects: []string{project}, BrokerToken: true}); err != nil {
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
	const undelivered = "private.BB.notifications.dispatch.issue.BB.BB-1.role.undelivered"
	ofTwoProjects := strings.NewReplacer("comment.created", "role.undelivered", `{"id":"c-1"}`, `{"event_projects":["BB","CC"]}`).Replace(payload)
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
		{"reader of one of the event's two projects", undelivered, []string{"BB"}, ofTwoProjects, false},
		{"reader of both of the event's projects", undelivered, []string{"BB", "CC"}, ofTwoProjects, true},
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
