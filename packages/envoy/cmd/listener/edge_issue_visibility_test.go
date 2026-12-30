package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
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
	withAccess := edgeFrameVerdict(nil, []string{"ALPHA", "PRIV"}, storedScope(payloadSession, subject, data))
	if withAccess.action != framePass || !bytes.Equal(withAccess.data(data), data) || !bytes.Contains(data, []byte(hidden)) {
		t.Fatal("the event for the token listing both projects must retain the original bytes and their private references")
	}
	withoutAccess := edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, data))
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
		p.PriorityFrom != nil || p.ResolvedPriority == nil || *p.ResolvedPriority != priority || p.Cause != nil || p.Forced == nil ||
		!slices.Equal(p.Forced.Past, []string{visible}) || !slices.Equal(p.Ancestors, []string{visible}) ||
		!slices.Equal(p.BlockedBy, []string{visible}) || !slices.Equal(p.Needs, []string{visible}) ||
		len(p.ReferencesChanged) != 1 || p.ReferencesChanged[0].ID != visible {
		t.Errorf("the event's own fields or public relationships changed: %s", envelope.Payload)
	}
	shown := original
	payload := original.Payload.(model.IssueEventPayload)
	payload.Parent, payload.PriorityFrom, payload.Cause = nil, nil, nil
	payload.BlockedBy, payload.Needs, payload.Ancestors = []string{visible}, []string{visible}, []string{visible}
	payload.ReferencesChanged = payload.ReferencesChanged[1:]
	payload.Forced = &model.ForcedCreate{Past: []string{visible}}
	shown.Payload = payload
	if untouched := routed(t, shown, subject, ""); !bytes.Equal(withoutAccess.data(data), untouched) {
		t.Errorf("the redacted frame differs from the frame of an event with nothing hidden:\n%s\n%s", withoutAccess.data(data), untouched)
	}
}

func TestTheEdgeKeepsAReasonFromAReaderWhoMayNotSeeItsIssue(t *testing.T) {
	t.Parallel()
	const reason = "The words of this reason belong to one issue."
	for _, typ := range []string{"issue.updated", "issue.closed"} {
		for _, named := range []string{"PRIV-2", "ALPHA-2"} {
			t.Run(typ+" caused by "+named, func(t *testing.T) {
				cause := model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: named}
				original := issueEvent("ALPHA", typ, model.IssueEventPayload{
					Issue: model.Issue{Key: "ALPHA-1", Title: "The reader's issue", Status: "todo"}, Reason: new(reason), Cause: &cause,
				})
				subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", typ)
				data := routed(t, original, subject, "")
				verdict := edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, data))
				if verdict.action != framePass {
					t.Fatalf("the reader of ALPHA did not receive the event: %+v", verdict)
				}
				relayed := verdict.data(data)
				if named == "ALPHA-2" {
					if !bytes.Equal(relayed, data) || !bytes.Contains(data, []byte(reason)) {
						t.Fatalf("a reason given on a visible issue changed: %s", relayed)
					}
				} else if bytes.Contains(relayed, []byte(reason)) || bytes.Contains(relayed, []byte(named)) || !bytes.Contains(relayed, []byte("The reader's issue")) {
					t.Fatalf("the event must lose the reason and its private issue, and nothing else: %s", relayed)
				}
			})
		}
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
			full := edgeFrameVerdict(nil, []string{"ALPHA", "PRIV"}, storedScope(payloadSession, subject, original))
			if full.action != framePass || !bytes.Equal(full.data(original), original) || !bytes.Contains(original, []byte(hidden)) {
				t.Fatal("a token listing both projects did not receive the original")
			}
			limited := edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, original))
			if limited.action != framePass {
				t.Fatalf("the parent-only token did not receive the comment: %+v", limited)
			}
			data := limited.data(original)
			var envelope contracts.Envelope
			if err := json.Unmarshal(data, &envelope); err != nil {
				t.Fatal(err)
			}
			var got struct{ Payload model.CommentEventPayload }
			if err := json.Unmarshal([]byte(envelope.Payload), &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Payload.ReferencesChanged) != 1 || got.Payload.ReferencesChanged[0].ID != "ALPHA-2" {
				t.Fatalf("references_changed must keep the visible issue only: %+v", got.Payload.ReferencesChanged)
			}
			if author.Kind != "system" {
				if got.Payload.Body != body {
					t.Fatalf("the person's identical comment body changed: got %q, want %q", got.Payload.Body, body)
				}
			} else if bytes.Contains(data, []byte(hidden)) || bytes.Contains(data, []byte("triage")) ||
				!bytes.Contains(data, []byte("ALPHA-2 moved from")) {
				t.Fatalf("the generated comment must keep the visible move only: %s", data)
			}
		})
	}
}

func TestEdgeProjectsReplyBlockFromItsSourceProjects(t *testing.T) {
	t.Parallel()
	const privateText = "PRIV-2 moved from triage to done"
	const replyBody = "This reply stays visible."
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	event := issueEvent("ALPHA", "comment.created", map[string]any{
		"id": commentID, "author": payloadPerson, "body": replyBody,
		"reply_block_projects": []string{"PRIV"},
		"reply_block": model.ReplyBlock{Node: "comment/00000000-0000-4000-8000-000000000001#b2", BlockID: "b2",
			Text: privateText, Quote: new("triage")},
	})
	data := routed(t, event, subject, "")
	authorized := edgeFrameVerdict(nil, []string{"ALPHA", "PRIV"}, storedScope(payloadSession, subject, data))
	if authorized.action != framePass || !bytes.Equal(authorized.data(data), data) {
		t.Fatalf("the authorized reader must receive the unchanged copy: %+v", authorized)
	}
	limited := edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, data))
	if limited.action != framePass || !bytes.Contains(limited.data(data), []byte(replyBody)) ||
		bytes.Contains(limited.data(data), []byte("triage")) || bytes.Contains(limited.data(data), []byte("PRIV")) {
		t.Errorf("the limited reader must receive the reply, not its private quotation or source projects: %s", limited.data(data))
	}
}

func TestEdgeProjectsStatusSummaryFromOutbox(t *testing.T) {
	t.Parallel()
	const hidden = "PRIV-2"
	body := "Dispatch reopened this issue because " + hidden + " is open."
	author := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	event := issueEvent("ALPHA", "comment.created", model.CommentEventPayload{
		Comment: model.Comment{ID: commentID, Author: author, Body: body},
	})
	event.Actor = author
	item, _, err := outbox.Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", event.Type)
	item.Topic = subject
	raw := marshalListenerEnvelope(t, item)
	if !strings.Contains(item.PayloadSummary, hidden) {
		t.Fatalf("outbox did not include the issue in the old summary: %q", item.PayloadSummary)
	}
	allowed := edgeFrameVerdict(nil, []string{"ALPHA", "PRIV"}, storedScope(payloadSession, subject, raw))
	if allowed.action != framePass || !bytes.Equal(allowed.data(raw), raw) {
		t.Fatal("authorized reader's summary changed")
	}
	limited := edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, raw))
	if limited.action != framePass {
		t.Fatalf("limited reader must keep the event: %+v", limited)
	}
	var shown contracts.Envelope
	if err := json.Unmarshal(limited.data(raw), &shown); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(shown.PayloadSummary, hidden) || strings.Contains(shown.Payload, hidden) ||
		!strings.Contains(shown.PayloadSummary, "an issue is open") {
		t.Errorf("limited reader's projected event and summary: %+v", shown)
	}
}
