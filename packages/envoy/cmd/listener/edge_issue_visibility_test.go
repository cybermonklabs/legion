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
