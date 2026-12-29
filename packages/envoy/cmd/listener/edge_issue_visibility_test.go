package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheEdgeProjectsIssueRelationshipsForItsReader(t *testing.T) {
	t.Parallel()
	const hidden, visible = "PRIV-2", "ALPHA-2"
	const priority = 1
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "issue.updated")
	data := dispatchFrame(t, "issue.updated on ALPHA-1, naming PRIV-2 and ALPHA-2 in its relationships")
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
	var event struct {
		Payload struct {
			Key              string  `json:"key"`
			Title            string  `json:"title"`
			Status           string  `json:"status"`
			Parent           *string `json:"parent"`
			PriorityFrom     *string `json:"priority_from"`
			ResolvedPriority *int    `json:"resolved_priority"`
			Cause            *struct {
				Kind string `json:"kind"`
			} `json:"cause"`
			Forced *struct {
				Past []string `json:"past"`
			} `json:"forced"`
			Ancestors         []string `json:"ancestors"`
			BlockedBy         []string `json:"blocked_by"`
			Needs             []string `json:"needs"`
			ReferencesChanged []struct {
				ID string `json:"id"`
			} `json:"references_changed"`
		} `json:"payload"`
	}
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
	if untouched := dispatchFrame(t, "issue.updated on ALPHA-1, naming ALPHA-2 alone in its relationships"); !bytes.Equal(withoutAccess.data(data), untouched) {
		t.Errorf("the redacted frame differs from the frame of an event with nothing hidden:\n%s\n%s", withoutAccess.data(data), untouched)
	}
}

func TestTheEdgeProjectsStoredGeneratedStatusComments(t *testing.T) {
	t.Parallel()
	const hidden = "PRIV-2"
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	for _, author := range []string{"system", "user"} {
		t.Run(author, func(t *testing.T) {
			original := dispatchFrame(t, "a comment on ALPHA-1 listing PRIV-2's move, by "+author)
			full := edgeFrameVerdict(nil, []string{"ALPHA", "PRIV"}, storedScope(payloadSession, subject, original))
			if full.action != framePass || !bytes.Equal(full.data(original), original) || !bytes.Contains(original, []byte(hidden)) {
				t.Fatal("a token listing both projects did not receive the original")
			}
			limited := edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, original))
			if limited.action != framePass {
				t.Fatalf("the parent-only token did not receive the comment: %+v", limited)
			}
			data := limited.data(original)
			if author != "system" {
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

func TestEdgeProjectsReplyBlockFromItsSourceProjects(t *testing.T) {
	t.Parallel()
	const replyBody = "This reply stays visible."
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	data := dispatchFrame(t, "a reply on ALPHA-1 quoting a block of PRIV, naming its source project")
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
	raw := dispatchFrame(t, "the outbox's copy of a status comment on ALPHA-1 naming PRIV-2 in its summary")
	var item contracts.Envelope
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	if !strings.Contains(item.PayloadSummary, hidden) {
		t.Fatalf("%s's frame names no %s in its summary: %q", dispatchFramesFile, hidden, item.PayloadSummary)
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
