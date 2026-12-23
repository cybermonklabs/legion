package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheEdgeProjectsIssueRelationshipsForItsReader(t *testing.T) {
	t.Parallel()
	const hidden, visible = "PRIV-2", "ALPHA-2"
	priority := 1
	original := issueEvent("ALPHA", "issue.updated", model.IssueEventPayload{
		Issue: model.Issue{
			Key: "ALPHA-1", Title: "The reader's issue", Status: "todo",
			Parent: new(hidden), BlockedBy: []string{hidden, visible}, Needs: []string{hidden, visible},
			PriorityFrom: new(hidden), ResolvedPriority: &priority,
		},
		Ancestors: []string{hidden, visible},
		ReferenceChangesPayload: model.ReferenceChangesPayload{ReferencesChanged: []model.ChangedReference{
			{Kind: "issue", ID: hidden}, {Kind: "issue", ID: visible},
		}},
		Forced: &model.ForcedCreate{Past: []string{hidden, visible}},
		Cause:  &model.IssueEventCause{Kind: model.IssueEventCauseRank, Issue: hidden},
	})
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", original.Type)
	data := routed(t, original, subject, "")
	withAccess := edgeFrameVerdict(nil, payloadSession, []string{"ALPHA", "PRIV"}, subject, data)
	if withAccess.action != framePass || !bytes.Equal(withAccess.data(data), data) || !bytes.Contains(data, []byte(hidden)) {
		t.Fatal("the event for the token listing both projects must retain the original bytes and their private references")
	}
	withoutAccess := edgeFrameVerdict(nil, payloadSession, []string{"ALPHA"}, subject, data)
	if withoutAccess.action != framePass {
		t.Fatalf("the token listing only the event's project should receive the visible event: %+v", withoutAccess)
	}
	if bytes.Contains(withoutAccess.data(data), []byte(hidden)) {
		t.Fatalf("the event names a private issue: %s", withoutAccess.data(data))
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(withoutAccess.data(data), &envelope); err != nil {
		t.Fatal(err)
	}
	var event struct{ Payload model.IssueEventPayload }
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		t.Fatal(err)
	}
	p := event.Payload
	if p.Key != "ALPHA-1" || p.Title != "The reader's issue" || p.Status != "todo" || p.Parent != nil ||
		p.PriorityFrom != nil || p.ResolvedPriority != nil || p.Cause != nil || p.Forced == nil ||
		!slices.Equal(p.Forced.Past, []string{visible}) || !slices.Equal(p.Ancestors, []string{visible}) ||
		!slices.Equal(p.BlockedBy, []string{visible}) || !slices.Equal(p.Needs, []string{visible}) ||
		len(p.ReferencesChanged) != 1 || p.ReferencesChanged[0].ID != visible {
		t.Errorf("the event's own fields or public relationships changed: %s", envelope.Payload)
	}
}

func TestTheEdgeProjectsStoredGeneratedStatusComments(t *testing.T) {
	t.Parallel()
	const hidden = "PRIV-2"
	body := "Dispatch changed the issues below.\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)\n- ALPHA-2 moved from `todo` to `done` (`include_children`)"
	system := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	for _, author := range []model.Actor{system, payloadPerson} {
		t.Run(author.Kind, func(t *testing.T) {
			event := issueEvent("ALPHA", "comment.created", model.CommentEventPayload{
				Comment: model.Comment{ID: commentID, Author: author, Body: body},
				ReferenceChangesPayload: model.ReferenceChangesPayload{ReferencesChanged: []model.ChangedReference{
					{Kind: "issue", ID: hidden}, {Kind: "issue", ID: "ALPHA-2"},
				}},
			})
			event.Actor = author
			original := routed(t, event, subject, "")
			full := edgeFrameVerdict(nil, payloadSession, []string{"ALPHA", "PRIV"}, subject, original)
			if full.action != framePass || !bytes.Equal(full.data(original), original) || !bytes.Contains(original, []byte(hidden)) {
				t.Fatal("a token listing both projects did not receive the original")
			}
			limited := edgeFrameVerdict(nil, payloadSession, []string{"ALPHA"}, subject, original)
			if limited.action != framePass {
				t.Fatalf("the parent-only token did not receive the comment: %+v", limited)
			}
			data := limited.data(original)
			if author.Kind != "system" {
				if !bytes.Equal(data, original) {
					t.Fatal("the person's identical comment changed")
				}
			} else if bytes.Contains(data, []byte(hidden)) || bytes.Contains(data, []byte("triage")) ||
				!bytes.Contains(data, []byte("ALPHA-2 moved from")) {
				t.Fatalf("the generated comment must keep the visible move only: %s", data)
			}
		})
	}
}
