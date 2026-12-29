package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/session"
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
	event := issueEvent("ALPHA", "comment.created", map[string]any{
		"id": commentID, "author": author, "body": body,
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

func TestFramesNameNoSessionTheirReaderMayNotKnow(t *testing.T) {
	t.Parallel()
	const hiddenSession, body = "ses_hidden", "Readable words."
	hidden := model.Actor{Kind: "session", ID: hiddenSession, Project: new("PRIV")}
	system := model.Actor{Kind: "system", ID: "dispatch"}
	own := contracts.LegacyAgentSubject(payloadSession)
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{
		MachineID: "test-machine", Projects: []string{"ALPHA"}, BrokerToken: true,
	}); err != nil {
		t.Fatal(err)
	}
	type reader func(subject string, data []byte) frameVerdict
	edge := func(projects ...string) reader {
		return func(subject string, data []byte) frameVerdict {
			return edgeFrameVerdict(nil, projects, storedScope(payloadSession, subject, data))
		}
	}
	shared := func(private ...string) reader {
		listing := newPrivateProjects(nil, nil)
		listing.view.Store(&privateProjectsView{projects: private, readAt: listing.now(), known: true})
		relays := &sessionRelays{sessions: rig.deps.sessions, private: listing}
		return func(subject string, data []byte) frameVerdict {
			return relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: subject, Data: data})
		}
	}
	limited := map[string]reader{"edge": edge("ALPHA"), "shared": shared("PRIV")}
	published := func(kind string, actor model.Actor, payload map[string]any) (string, []byte) {
		t.Helper()
		event := issueEvent("ALPHA", kind, payload)
		event.Actor = actor
		item, _, err := outbox.Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		item.Topic = contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", kind)
		return item.Topic, marshalListenerEnvelope(t, item)
	}
	direct := func(target string) []byte {
		payload := message("", body, "session:"+target)
		payload.Author = hidden
		event := apiEvent("", "message.created", payload)
		event.Actor = hidden
		return sent(t, event, map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", "")
	}
	type payload struct {
		Author      *model.Actor `json:"author"`
		By          *model.Actor `json:"by"`
		Body        string       `json:"body"`
		SessionID   string       `json:"session_id"`
		AskSessions []string     `json:"ask_sessions"`
	}
	type shownEvent struct {
		Actor   model.Actor `json:"actor"`
		Payload payload     `json:"payload"`
	}
	for _, row := range []struct {
		name    string
		frame   func() (string, []byte)
		want    shownEvent
		summary string
		whole   bool
	}{
		{"a comment of a hidden session", func() (string, []byte) {
			return published("comment.created", hidden, map[string]any{"id": commentID, "author": hidden, "body": body})
		}, shownEvent{system, payload{Author: &system, Body: body}}, "ALPHA-1 comment created: " + body, true},
		{"the reader's own follow by a hidden session", func() (string, []byte) {
			return published("ask.follower_added", hidden, map[string]any{"ask_id": "ask", "session_id": payloadSession, "by": hidden})
		}, shownEvent{system, payload{By: &system, SessionID: payloadSession}}, "ALPHA-1 ask follower_added: " + payloadSession, true},
		{"a hidden session's own follow of an ask", func() (string, []byte) {
			return published("ask.follower_added", hidden, map[string]any{"ask_id": "ask", "session_id": hiddenSession, "by": hidden})
		}, shownEvent{system, payload{By: &system}}, "ALPHA-1 ask follower_added", false},
		{"a hidden session's own follow of a thread", func() (string, []byte) {
			return published("thread.follower_added", hidden, map[string]any{"comment_id": commentID, "session_id": hiddenSession, "by": hidden})
		}, shownEvent{system, payload{By: &system}}, "ALPHA-1 thread follower_added", false},
		{"a reply on the reader's own ask", func() (string, []byte) {
			return published("comment.created", payloadPerson, map[string]any{"id": commentID, "author": payloadPerson, "body": body,
				"ask_sessions": []string{payloadSession, hiddenSession}})
		}, shownEvent{payloadPerson, payload{Author: &payloadPerson, Body: body, AskSessions: []string{payloadSession}}}, "ALPHA-1 comment created: " + body, false},
		{"a reply on another session's ask", func() (string, []byte) {
			return published("comment.created", payloadPerson, map[string]any{"id": commentID, "author": payloadPerson, "body": body,
				"ask_sessions": []string{hiddenSession}})
		}, shownEvent{payloadPerson, payload{Author: &payloadPerson, Body: body, AskSessions: []string{}}}, "ALPHA-1 comment created: " + body, false},
		{"a hidden session's direct message", func() (string, []byte) {
			return own, direct(payloadSession)
		}, shownEvent{system, payload{Author: &system, Body: body}}, "approved, go ahead", true},
	} {
		subject, data := row.frame()
		if !bytes.Contains(data, []byte(hiddenSession)) {
			t.Fatalf("%s: the stored frame names no hidden session: %s", row.name, data)
		}
		for name, read := range limited {
			t.Run(row.name+"/"+name, func(t *testing.T) {
				verdict := read(subject, data)
				if verdict.action != framePass {
					t.Fatalf("the readable frame is withheld: %+v", verdict)
				}
				if shown := verdict.data(data); bytes.Contains(shown, []byte(hiddenSession)) || bytes.Contains(shown, []byte("PRIV")) {
					t.Errorf("the frame names the hidden session: %s", shown)
				}
				var envelope contracts.Envelope
				if err := json.Unmarshal(verdict.data(data), &envelope); err != nil {
					t.Fatal(err)
				}
				var got shownEvent
				var targeted struct {
					Event json.RawMessage `json:"event"`
				}
				event := json.RawMessage(envelope.Payload)
				if err := json.Unmarshal(event, &targeted); err != nil {
					t.Fatal(err)
				}
				if targeted.Event != nil {
					event = targeted.Event
				}
				if err := json.Unmarshal(event, &got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, row.want) || envelope.PayloadSummary != row.summary {
					t.Errorf("the frame shows %s with summary %q, want %+v with %q", event, envelope.PayloadSummary, row.want, row.summary)
				}
			})
		}
		whole := map[string]reader{"an all-public deployment": shared()}
		if row.whole {
			whole["an edge token of both projects"] = edge("ALPHA", "PRIV")
		}
		for name, read := range whole {
			t.Run(row.name+"/"+name, func(t *testing.T) {
				if verdict := read(subject, data); verdict.action != framePass || !bytes.Equal(verdict.data(data), data) {
					t.Errorf("a reader of every project gets %+v %s, want the stored bytes", verdict, verdict.data(data))
				}
			})
		}
	}
	for name, read := range limited {
		if verdict := read(own, direct("ses_other")); verdict.action != frameDrop {
			t.Errorf("%s: a direct message to another session is not withheld: %+v", name, verdict)
		}
	}
}
