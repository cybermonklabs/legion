package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

func TestReferenceFramesKeepPublicBytesAndProjectUnknownItemsWhenPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{
		MachineID: "test-machine", Projects: []string{"ALPHA", "PRIV"}, BrokerToken: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, private := range []bool{false, true} {
		listing := newPrivateProjects(nil, nil)
		projects := []string{}
		if private {
			projects = []string{"PRIV"}
		}
		listing.view.Store(&privateProjectsView{projects: projects, readAt: listing.now(), known: true})
		relays := &sessionRelays{sessions: rig.deps.sessions, private: listing}
		for _, kind := range []string{
			"issue.created", "issue.updated", "issue.closed", "artifact.created", "artifact.version",
			"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
			"comment.created", "comment.edited", "comment.deleted", "comment.answered", "comment.resolved", "comment.reopened", "comment.anchor_refreshed",
			"suggestion.accepted", "suggestion.rejected", "message.created", "message.edited", "message.deleted", "message.answered", "references.published",
		} {
			t.Run(kind+map[bool]string{false: "/public", true: "/private"}[private], func(t *testing.T) {
				subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", kind)
				data := routed(t, issueEvent("ALPHA", kind, map[string]any{
					"kind": "question", "body": "Guess PRIV-1", "question": "Guess PRIV-1",
					"references_changed": []map[string]string{
						{"kind": "issue", "id": "ALPHA-2"},
						{"kind": "ask", "id": "old-ask"},
						{"kind": "artifact", "id": "file", "ref": "dispatch://agent/hidden-session/artifact/secret-name"},
					},
				}), subject, "")
				verdict := relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: subject, Data: data})
				if verdict.action != framePass {
					t.Fatalf("readable event withheld: %+v", verdict)
				}
				if !private {
					if !bytes.Equal(verdict.data(data), data) {
						t.Fatalf("all-public frame changed: %s", verdict.data(data))
					}
					return
				}
				var envelope contracts.Envelope
				if err := json.Unmarshal(verdict.data(data), &envelope); err != nil {
					t.Fatal(err)
				}
				var event struct {
					Payload struct {
						Body       string
						References []contracts.DispatchReference `json:"references_changed"`
					}
				}
				if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
					t.Fatal(err)
				}
				if event.Payload.Body != "Guess PRIV-1" || len(event.Payload.References) != 1 || event.Payload.References[0].ID != "ALPHA-2" ||
					bytes.Contains(verdict.data(data), []byte("hidden-session")) || bytes.Contains(verdict.data(data), []byte("secret-name")) {
					t.Fatalf("unknown reference leaked or visible text changed: %s", verdict.data(data))
				}
			})
		}
	}
}

func TestEdgeReferenceFramesUseRecordedProjectAndHideUnknownItems(t *testing.T) {
	t.Parallel()
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "message.created")
	data := routed(t, issueEvent("ALPHA", "message.created", map[string]any{
		"body": "Guess PRIV-1", "references_changed": []contracts.DispatchReference{
			{Kind: "ask", ID: "visible-document-ask", Project: new("ALPHA")},
			{Kind: "artifact", ID: "private-file", Project: new("PRIV")},
			{Kind: "artifact", ID: "unknown-file", Ref: "dispatch://agent/hidden-session/artifact/secret-name"},
		},
	}), subject, "")
	verdict := edgeFrameVerdict(nil, payloadSession, []string{"ALPHA"}, subject, data)
	if verdict.action != framePass || !bytes.Contains(verdict.data(data), []byte("visible-document-ask")) ||
		bytes.Contains(verdict.data(data), []byte("private-file")) || bytes.Contains(verdict.data(data), []byte("hidden-session")) {
		t.Fatalf("edge reference projection: %+v %s", verdict, verdict.data(data))
	}
}
