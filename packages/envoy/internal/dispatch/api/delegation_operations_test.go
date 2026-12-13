package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type delegationOperation struct {
	name, method, path, kind, event string
	body                            map[string]any
}

func delegationOperations(prefix string, scene delegationScene) []delegationOperation {
	commentReply, messageReply := "/reply", "/reply"
	resolveMethod, resolvePath := http.MethodPost, prefix+"/comments/"+scene.comment+"/resolve"
	resolveBody := map[string]any{}
	if prefix == "/api/v2" {
		commentReply, messageReply = "/replies", "/replies"
		resolveMethod, resolvePath = http.MethodPut, prefix+"/comments/"+scene.comment+"/state"
		resolveBody["state"] = "resolved"
	}
	return []delegationOperation{
		{"issue comment", http.MethodPost, prefix + "/issues/" + scene.issue + "/comments", "comment", "comment.created", map[string]any{"body": "A text-only answer with **Markdown**."}},
		{"issue anchored comment", http.MethodPost, prefix + "/issues/" + scene.issue + "/comments", "comment", "comment.created", map[string]any{"body": "On that passage.", "anchor": map[string]any{"artifact": "spec", "quote": "A passage."}}},
		{"comment thread reply", http.MethodPost, prefix + "/issues/" + scene.issue + "/comments", "comment", "comment.created", map[string]any{"body": "On that remark.", "reply_to": scene.comment, "reply_to_block": "b1", "quote": "A remark", "occurrence": 0}},
		{"ask thread reply", http.MethodPost, prefix + "/issues/" + scene.issue + "/comments", "comment", "comment.created", map[string]any{"body": "The question's answer as discussion.", "ask_id": scene.ask, "turn": "human"}},
		{"document anchored comment", http.MethodPost, prefix + "/artifacts/" + scene.document + "/comments", "comment", "comment.created", map[string]any{"body": "On the project notes.", "anchor": map[string]any{"artifact": scene.document, "quote": "A project document."}}},
		{"document thread reply", http.MethodPost, prefix + "/artifacts/" + scene.document + "/comments", "comment", "comment.created", map[string]any{"body": "A document reply.", "reply_to": scene.documentComment}},
		{"mention delivery reply", http.MethodPost, prefix + "/comments/" + scene.mentioned + commentReply, "comment", "comment.answered", map[string]any{"body": "The mentioned subject answers.", "attempt": 1, "reply_to_block": "b1", "quote": "Can you answer?", "occurrence": 0}},
		{"issue message", http.MethodPost, prefix + "/issues/" + scene.issue + "/messages", "message", "message.created", map[string]any{"body": "A message from the subject."}},
		{"message thread reply", http.MethodPost, prefix + "/issues/" + scene.issue + "/messages", "message", "message.answered", map[string]any{"body": "A message-thread answer.", "in_reply_to": scene.message, "in_reply_to_block": "b1", "quote": "A note", "occurrence": 0}},
		{"message delivery reply", http.MethodPost, prefix + "/messages/" + scene.delivered + messageReply, "message", "message.answered", map[string]any{"body": "The delivered subject answers.", "attempt": 1, "in_reply_to_block": "b1", "quote": "An issue delivery.", "occurrence": 0}},
		{"resolve thread", resolveMethod, resolvePath, "resolution", "comment.resolved", resolveBody},
	}
}

func (rig *delegationAPIRig) requireRecordedOperation(t *testing.T, operation delegationOperation, response *httptest.ResponseRecorder) string {
	t.Helper()
	status := http.StatusCreated
	if operation.kind == "resolution" {
		status = http.StatusOK
	}
	requireDelegationStatus(t, operation.name, response, status)
	var written struct {
		ID         string       `json:"id"`
		Author     model.Actor  `json:"author"`
		Resolved   bool         `json:"resolved"`
		ResolvedBy *model.Actor `json:"resolved_by"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &written); err != nil || written.ID == "" {
		t.Fatalf("decode %s's write: %s (%v)", operation.name, response.Body.String(), err)
	}
	if operation.kind == "resolution" {
		if !written.Resolved || written.ResolvedBy == nil {
			t.Fatalf("resolution = %s; want resolved_by", response.Body.String())
		}
		rig.requireActor(t, operation.name+" response resolver", *written.ResolvedBy)
		if written.Author.Kind != "user" || written.Author.ID != "alice" {
			t.Fatalf("resolution replaced the original author: %+v", written.Author)
		}
	} else {
		rig.requireActor(t, operation.name+" response", written.Author)
	}

	path := "/api/v1/comments/" + written.ID
	if operation.kind == "message" {
		path = "/api/v1/messages/" + written.ID
	}
	read := rig.asPerson(t, http.MethodGet, path, nil)
	requireDelegationStatus(t, operation.name+" read", read, http.StatusOK)
	var thread struct {
		Comment struct {
			Author     model.Actor  `json:"author"`
			ResolvedBy *model.Actor `json:"resolved_by"`
		} `json:"comment"`
		Message model.Message   `json:"message"`
		Replies []model.Message `json:"replies"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &thread); err != nil {
		t.Fatal(err)
	}
	switch operation.kind {
	case "resolution":
		if thread.Comment.ResolvedBy == nil {
			t.Fatalf("resolution read has no resolver: %s", read.Body.String())
		}
		rig.requireActor(t, operation.name+" read resolver", *thread.Comment.ResolvedBy)
	case "message":
		actor, found := thread.Message.Author, thread.Message.ID == written.ID
		for _, reply := range thread.Replies {
			if reply.ID == written.ID {
				actor, found = reply.Author, true
			}
		}
		if !found {
			t.Fatalf("message read omitted %s: %s", written.ID, read.Body.String())
		}
		rig.requireActor(t, operation.name+" read", actor)
	default:
		rig.requireActor(t, operation.name+" read", thread.Comment.Author)
	}
	rig.requireOperationEvent(t, operation, written.ID)
	return written.ID
}

func (rig *delegationAPIRig) requireOperationEvent(t *testing.T, operation delegationOperation, id string) json.RawMessage {
	t.Helper()
	read := rig.asPerson(t, http.MethodGet, "/api/v1/events/log?limit=1000", nil)
	requireDelegationStatus(t, operation.name+" event log", read, http.StatusOK)
	logged := decodeBody[[]struct {
		Type    string          `json:"type"`
		Actor   model.Actor     `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}](t, read)
	for _, event := range logged {
		if event.Type != operation.event {
			continue
		}
		var payload struct {
			ID         string       `json:"id"`
			Author     model.Actor  `json:"author"`
			ResolvedBy *model.Actor `json:"resolved_by"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ID != id {
			continue
		}
		rig.requireActor(t, operation.name+" event actor", event.Actor)
		if operation.kind == "resolution" {
			if payload.ResolvedBy == nil {
				t.Fatalf("resolution event has no resolved_by: %s", event.Payload)
			}
			rig.requireActor(t, operation.name+" event resolver", *payload.ResolvedBy)
		} else {
			rig.requireActor(t, operation.name+" event payload author", payload.Author)
		}
		return event.Payload
	}
	t.Fatalf("no %s event for %s in %s", operation.event, id, read.Body.String())
	return nil
}

func TestDelegationAllowedOperations(t *testing.T) {
	t.Parallel()
	rig := newDelegationAPIRig(t)
	own := seedProject(t, rig.brokerTokenRig, "ACME", "Delegated text answers")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			scene := rig.scene(t, own)
			for index, operation := range delegationOperations(prefix, scene) {
				t.Run(operation.name, func(t *testing.T) {
					key := fmt.Sprintf("allowed-%s-%d", strings.TrimPrefix(prefix, "/api/"), index)
					response := rig.send(t, operation.method, operation.path, operation.body, key)
					rig.requireRecordedOperation(t, operation, response)
				})
			}
			suffix := "/reply"
			if prefix == "/api/v2" {
				suffix = "/replies"
			}
			operation := delegationOperation{
				name: "own conversation reply", method: http.MethodPost, kind: "message", event: "message.answered",
				path: prefix + "/messages/" + scene.conversation + suffix,
				body: map[string]any{"attempt": 1, "body": "The stopped subject's conversation answer."},
			}
			rig.requireRecordedOperation(t, operation, rig.send(t, operation.method, operation.path, operation.body, ""))
			operation.name, operation.path = "own conversation follow-up", operation.path+"?follow_up=true"
			operation.body["body"] = "An additional text answer."
			rig.requireRecordedOperation(t, operation, rig.send(t, operation.method, operation.path, operation.body, ""))

			other := createdID(t, postAgentMessage(t, rig.handler, "another-subject", map[string]any{"body": "Not this subject's question.", "delivery": "btw"}, "alice"))
			before := delegationEffectSnapshot(t, rig)
			refused := rig.send(t, http.MethodPost, prefix+"/messages/"+other+suffix, map[string]any{"attempt": 1, "body": "Not my delivery."}, "other-conversation-"+strings.TrimPrefix(prefix, "/api/"))
			if refused.Code != http.StatusForbidden {
				t.Fatalf("another subject's conversation = %d %s; want 403", refused.Code, refused.Body.String())
			}
			if after := delegationEffectSnapshot(t, rig); before != after {
				t.Fatalf("another subject's refused conversation reply changed state: before=%s after=%s", before, after)
			}
		})
	}

	for _, read := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/issues/" + own.issue, nil},
		{http.MethodGet, "/api/v2/issues/" + own.issue, nil},
		{http.MethodGet, "/api/v1/whoami", nil},
		{http.MethodGet, "/api/v2/me", nil},
		{http.MethodGet, "/api/v2/openapi", nil},
		{http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{"markdown": "A **text** answer."}},
		{http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": "A **text** answer."}},
		{http.MethodPost, "/api/v1/markdown/file-round-trip", map[string]any{"file": "QSAgdGV4dC4K"}},
		{http.MethodPost, "/api/v2/markdown-file-round-trips", map[string]any{"file": "QSAgdGV4dC4K"}},
		{http.MethodPost, "/api/v1/projects/ACME/related", map[string]any{"title": "", "text": "", "keywords_only": true}},
		{http.MethodPost, "/api/v2/projects/ACME/related-searches", map[string]any{"title": "", "text": "", "keywords_only": true}},
	} {
		t.Run(read.method+" "+read.path, func(t *testing.T) {
			response := rig.send(t, read.method, read.path, read.body, "")
			requireDelegationStatus(t, "session read or computation", response, http.StatusOK)
		})
	}
	wrong := rig.send(t, http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": "a\x00b"}, "")
	if wrong.Code != http.StatusBadRequest || gateRefusalOf(wrong).Code != "NUL_CHARACTER" {
		t.Fatalf("ordinary computation input validation = %d %s; want 400 NUL_CHARACTER", wrong.Code, wrong.Body.String())
	}
}
