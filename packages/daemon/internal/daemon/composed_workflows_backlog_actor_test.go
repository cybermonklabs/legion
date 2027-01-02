package daemon

import (
	"encoding/json"
	"testing"
)

const composedTestPersonLogin = "workflow-person@example.test"

type composedBacklogMoveActor struct {
	Kind   string          `json:"kind"`
	ID     string          `json:"id"`
	Proven bool            `json:"proven"`
	Owner  json.RawMessage `json:"owner,omitempty"`
	Act    json.RawMessage `json:"act,omitempty"`
}

type composedBacklogMoveEvent struct {
	ID      int64                    `json:"id"`
	Seq     int64                    `json:"seq"`
	Type    string                   `json:"type"`
	Actor   composedBacklogMoveActor `json:"actor"`
	Payload struct {
		Status string `json:"status"`
	} `json:"payload"`
}

func (event composedBacklogMoveEvent) provesPersonMove(login string, beforeSeq, moveSeq int64) bool {
	return event.ID > 0 && event.Type == "issue.updated" && event.Payload.Status == "backlog" &&
		event.Seq == moveSeq && event.Seq > beforeSeq &&
		login != "" && event.Actor.Kind == "user" && event.Actor.ID == login && event.Actor.Proven &&
		event.Actor.Owner == nil && event.Actor.Act == nil
}

func TestComposedBacklogMoveRequiresTheSignedInPerson(t *testing.T) {
	t.Parallel()
	const person = composedTestPersonLogin
	const actor = `{"kind":"user","id":"workflow-person@example.test","proven":true}`
	for _, tc := range []struct {
		name     string
		kind     string
		actor    string
		status   string
		before   int64
		moveSeq  int64
		accepted bool
	}{
		{"cookie person", "issue.updated", actor, "backlog", 41, 42, true},
		{"trusted smoke header", "issue.updated", `{"kind":"user","id":"smoke","proven":true}`, "backlog", 41, 42, false},
		{"issuer username", "issue.updated", `{"kind":"user","id":"testpool_workflow-person@example.test","proven":true}`, "backlog", 41, 42, false},
		{"unproven person", "issue.updated", `{"kind":"user","id":"workflow-person@example.test"}`, "backlog", 41, 42, false},
		{"session", "issue.updated", `{"kind":"session","id":"workflow-person@example.test","proven":true}`, "backlog", 41, 42, false},
		{"delegated actor", "issue.updated", `{"kind":"user","id":"workflow-person@example.test","proven":true,"act":{}}`, "backlog", 41, 42, false},
		{"owner present", "issue.updated", `{"kind":"user","id":"workflow-person@example.test","proven":true,"owner":null}`, "backlog", 41, 42, false},
		{"old transition", "issue.updated", actor, "backlog", 42, 42, false},
		{"different transition", "issue.updated", actor, "backlog", 41, 43, false},
		{"other event", "issue.created", actor, "backlog", 41, 42, false},
		{"other status", "issue.updated", actor, "todo", 41, 42, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var event composedBacklogMoveEvent
			if err := json.Unmarshal([]byte(`{"id":81,"seq":42,"type":"`+tc.kind+`","actor":`+tc.actor+`,"payload":{"status":"`+tc.status+`"}}`), &event); err != nil {
				t.Fatal(err)
			}
			if accepted := event.provesPersonMove(person, tc.before, tc.moveSeq); accepted != tc.accepted {
				t.Fatalf("the issue.updated actor assertion accepted the event = %v, want %v", accepted, tc.accepted)
			}
		})
	}
}
