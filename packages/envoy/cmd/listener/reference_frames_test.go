package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

func TestReferenceFramesKeepPublicBytesAndProjectUnknownItemsWhenPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{
		MachineID: "test-machine", Projects: []string{"ALPHA", "PRIV"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli(),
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
				data := dispatchEventFrame(t, "ALPHA", kind, map[string]any{
					"kind": "question", "body": "Guess PRIV-1", "question": "Guess PRIV-1",
					"references_changed": []map[string]string{
						{"kind": "issue", "id": "ALPHA-2"},
						{"kind": "ask", "id": "old-ask"},
						{"kind": "artifact", "id": "file", "ref": "dispatch://agent/hidden-session/artifact/secret-name"},
					},
				}, subject, "")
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

func TestAQuoteOfUnknownSourceAndWhatHasNoProjectFollowSeparateRules(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	listing := newPrivateProjects(nil, nil)
	listing.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: listing.now(), known: true})
	relays := &sessionRelays{sessions: rig.deps.sessions, private: listing}
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	data := dispatchEventFrame(t, "ALPHA", "comment.created", map[string]any{
		"id": commentID, "body": "This reply stays visible.",
		"reply_block": map[string]any{
			"node": "comment/00000000-0000-4000-8000-000000000001#b2", "block_id": "b2", "text": "words of the quoted block",
		},
		"references_changed": []map[string]string{{"kind": "issue", "id": "ALPHA-2"}, {"kind": "ask", "id": "ask-without-project"}},
		"ask_sessions":       []string{"follower-without-project"},
	}, subject, "")
	for _, reader := range []struct {
		name     string
		projects []string
		quote    bool
	}{
		{"a reader who holds every private project", []string{"ALPHA", "PRIV"}, true},
		{"a reader who lacks a private project", []string{"ALPHA"}, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{
				MachineID: "test-machine", Projects: reader.projects, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli(),
			}); err != nil {
				t.Fatal(err)
			}
			verdict := relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: subject, Data: data})
			output := string(verdict.data(data))
			if verdict.action != framePass || !strings.Contains(output, "This reply stays visible.") || !strings.Contains(output, "ALPHA-2") {
				t.Fatalf("the readable part of the event is gone: %+v %s", verdict, output)
			}
			if shown := strings.Contains(output, "words of the quoted block"); shown != reader.quote {
				t.Errorf("the quote is shown: %t, want %t: %s", shown, reader.quote, output)
			}
			for _, hidden := range []string{"ask-without-project", "follower-without-project"} {
				if strings.Contains(output, hidden) {
					t.Errorf("the frame names %s, which has no project: %s", hidden, output)
				}
			}
		})
	}
}

func TestEdgeReferenceFramesUseRecordedProjectAndHideUnknownItems(t *testing.T) {
	t.Parallel()
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "message.created")
	data := dispatchEventFrame(t, "ALPHA", "message.created", map[string]any{
		"body": "Guess PRIV-1", "references_changed": []contracts.DispatchReference{
			{Kind: "ask", ID: "visible-document-ask", Project: new("ALPHA")},
			{Kind: "artifact", ID: "private-file", Project: new("PRIV")},
			{Kind: "artifact", ID: "unknown-file", Ref: "dispatch://agent/hidden-session/artifact/secret-name"},
		},
	}, subject, "")
	verdict := edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, data))
	if verdict.action != framePass || !bytes.Contains(verdict.data(data), []byte("visible-document-ask")) ||
		bytes.Contains(verdict.data(data), []byte("private-file")) || bytes.Contains(verdict.data(data), []byte("hidden-session")) {
		t.Fatalf("edge reference projection: %+v %s", verdict, verdict.data(data))
	}
}

func TestAFramesReferencesAreCountedByWhatItsSessionSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	for _, visible := range []int{contracts.CountedReferenceLimit, contracts.CountedReferenceLimit + 1} {
		references := make([]contracts.DispatchReference, visible)
		for index := range references {
			references[index] = contracts.DispatchReference{Kind: "issue", ID: "ALPHA-" + strconv.Itoa(index+2)}
		}
		shown := func(references []contracts.DispatchReference, projects ...string) []byte {
			data := dispatchEventFrame(t, "ALPHA", "comment.created", map[string]any{"id": commentID, "body": "Many names", "references_changed": references}, subject, "")
			verdict := lastFrameStep(edgeFrameVerdict(nil, projects, storedScope(payloadSession, subject, data)), data, true, payloadSession, rig.harness.config.logger)
			if verdict.action != framePass {
				t.Fatalf("the event of %d visible issues is withheld: %+v", visible, verdict)
			}
			return verdict.data(data)
		}
		beside := slices.Concat([]contracts.DispatchReference{{Kind: "issue", ID: "PRIV-1"}}, references)
		alone, besidePrivate := shown(references, "ALPHA"), shown(beside, "ALPHA")
		if !bytes.Equal(besidePrivate, alone) {
			t.Errorf("the frame that lists PRIV-1 too = %.600s, want the one that doesn't, %.600s", besidePrivate, alone)
		}
		if cut := bytes.Contains(alone, []byte("references_changed_truncated_kinds")); cut != (visible > contracts.CountedReferenceLimit) {
			t.Errorf("a frame of %d visible issues is cut: %t", visible, cut)
		}
		if both := shown(beside, "ALPHA", "PRIV"); !bytes.Contains(both, []byte("references_changed_truncated_kinds")) {
			t.Errorf("the frame of %d issues of both projects is whole for a session of both: %.600s", len(beside), both)
		}
	}
}
