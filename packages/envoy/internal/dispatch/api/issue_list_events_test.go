package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// rawLoggedEvent is one event of a read of the log as its raw JSON members, so absent keys stay
// distinct from JSON null.
type rawLoggedEvent = map[string]json.RawMessage

func rawLoggedEventHead(t *testing.T, event rawLoggedEvent) (int64, string) {
	t.Helper()
	var id int64
	var kind string
	if err := json.Unmarshal(event["id"], &id); err != nil {
		t.Fatalf("decode event id of %v: %v", event, err)
	}
	if err := json.Unmarshal(event["type"], &kind); err != nil {
		t.Fatalf("decode event type of %v: %v", event, err)
	}
	return id, kind
}

func eventIssueListJSON(list *model.EventIssueList) string {
	encoded, err := json.Marshal(list)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

func checkIssueLists(t *testing.T, what string, events []rawLoggedEvent, want map[int64]*model.EventIssueList) {
	t.Helper()
	seen := map[int64]bool{}
	for _, event := range events {
		id, kind := rawLoggedEventHead(t, event)
		expected, named := want[id]
		if !named {
			continue
		}
		seen[id] = true
		raw, carried := event["issue_list"]
		if expected == nil {
			if carried {
				t.Errorf("%s answers %s %d with issue_list %s, want no such member", what, kind, id, raw)
			}
			continue
		}
		if !carried {
			t.Errorf("%s answers %s %d without issue_list, want %s", what, kind, id, eventIssueListJSON(expected))
			continue
		}
		var rawMembers map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rawMembers); err != nil {
			t.Errorf("%s answers %s %d with invalid issue_list %s: %v", what, kind, id, raw, err)
			continue
		}
		_, hasPriority := rawMembers["resolved_priority"]
		wantPriority := len(expected.ResolvedPriority) > 0
		if hasPriority != wantPriority {
			t.Errorf("%s answers %s %d with resolved_priority present=%t (%s), want present=%t", what, kind, id, hasPriority, raw, wantPriority)
		}
		var got model.EventIssueList
		if err := json.Unmarshal(raw, &got); err != nil || eventIssueListJSON(&got) != eventIssueListJSON(expected) {
			t.Errorf("%s answers %s %d with issue_list %s, want %s", what, kind, id, raw, eventIssueListJSON(expected))
		}
	}
	for id := range want {
		if !seen[id] {
			t.Errorf("%s answers no event %d", what, id)
		}
	}
}

// TestEventsOfAnIssueCarryItsListFields inventories every actual event reader: v1 and v2 issue and
// document feeds, v1 and v2 global logs, /ws/live resumed replay and live delivery, and the
// comment-created reread used for targeted mentions (loadCommentCreatedEvent). Issue, comment,
// issue-message and ask events keep their event-time issue_list after later membership edits, while
// events with no issue owner and legacy rows without stored issue_list omit the member.
func TestEventsOfAnIssueCarryItsListFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	handler := rig.handler

	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "EIL", "name": "EIL project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssue := func(fields map[string]any) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %v: status=%d body=%s", fields, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}

	doc := createProjectDocument(t, handler, "EIL", "Standalone notes", "# Standalone\n\nNo issue owner.\n")
	parent := createIssue(map[string]any{"project": "EIL", "title": "The parent", "priority": 1})
	child := createIssue(map[string]any{
		"project": "EIL", "title": "The child", "parent": parent, "labels": []string{"ready"},
	})
	resumeAfter := eventHead(t, rig.database)

	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
		"status": "todo", "assignee": "bob",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("set child membership: status=%d body=%s", response.Code, response.Body.String())
	}
	comment := createThreadComment(t, handler, child, map[string]any{"body": "A comment on the child."}, "alice")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/messages",
		map[string]any{"body": "A message on the child."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("post message: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssueAsk(t, handler, child, "Ship the child?")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/comments",
		map[string]any{"body": "A comment on the project document."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("comment on project doc: status=%d body=%s", response.Code, response.Body.String())
	}
	seedEvents(t, rig.database, child, 1, 0)

	// Later membership edits must not alter any earlier event's stored issue_list.
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
		"status": "in_progress", "labels": []string{"shipped"}, "assignee": nil,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit child membership: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent,
		map[string]any{"priority": 2}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("move parent priority: status=%d body=%s", response.Code, response.Body.String())
	}
	createThreadComment(t, handler, child, map[string]any{"body": "A comment after the edits."}, "alice")

	feed := decodeBody[[]rawLoggedEvent](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child+"/events", nil, "alice"))
	byType := map[string][]int64{}
	for _, event := range feed {
		id, kind := rawLoggedEventHead(t, event)
		byType[kind] = append(byType[kind], id)
	}
	if len(byType["issue.created"]) != 1 || len(byType["issue.updated"]) != 3 ||
		len(byType["comment.created"]) != 2 || len(byType["message.created"]) != 1 ||
		len(byType["ask.opened"]) != 1 || len(byType["seeded"]) != 1 {
		t.Fatalf("unexpected child feed events: %v", byType)
	}

	docFeed := decodeBody[[]rawLoggedEvent](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+doc.ID+"/events", nil, "alice"))
	docWant := map[int64]*model.EventIssueList{}
	for _, event := range docFeed {
		id, _ := rawLoggedEventHead(t, event)
		docWant[id] = nil
	}
	if len(docWant) < 2 {
		t.Fatalf("expected artifact.created and comment.created on project doc, got %d", len(docWant))
	}

	makeList := func(status string, labels []string, assignee *string, resolved string) *model.EventIssueList {
		list := &model.EventIssueList{Status: status, Labels: labels, Assignee: assignee, Parent: model.KnownParent(&parent)}
		if resolved != "" {
			list.ResolvedPriority = json.RawMessage(resolved)
			list.Ancestors = []string{parent}
		}
		return list
	}
	createdSnapshot := makeList("triage", []string{"ready"}, new("alice"), "")
	beforeEdit := makeList("todo", []string{"ready"}, new("bob"), "1")
	afterMembershipEdit := makeList("in_progress", []string{"shipped"}, nil, "1")
	duringPriorityEdit := makeList("in_progress", []string{"shipped"}, nil, "")
	afterPriorityEdit := makeList("in_progress", []string{"shipped"}, nil, "2")

	issueWant := map[int64]*model.EventIssueList{
		byType["issue.created"][0]:   createdSnapshot,
		byType["issue.updated"][0]:   beforeEdit,
		byType["comment.created"][0]: beforeEdit,
		byType["message.created"][0]: beforeEdit,
		byType["ask.opened"][0]:      beforeEdit,
		byType["seeded"][0]:          nil,
		byType["issue.updated"][1]:   afterMembershipEdit,
		byType["issue.updated"][2]:   duringPriorityEdit,
		byType["comment.created"][1]: afterPriorityEdit,
	}

	globalLog := decodeBody[[]rawLoggedEvent](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "alice"))
	globalWant := map[int64]*model.EventIssueList{}
	for id, list := range issueWant {
		globalWant[id] = list
	}
	for id, list := range docWant {
		globalWant[id] = list
	}
	projectCreated := int64(0)
	for _, event := range globalLog {
		if id, kind := rawLoggedEventHead(t, event); kind == "project.created" {
			projectCreated = id
			globalWant[id] = nil
		}
	}
	if projectCreated == 0 {
		t.Fatalf("global log holds no project.created event")
	}

	resumedWant := map[int64]*model.EventIssueList{}
	for id, list := range globalWant {
		if id > resumeAfter {
			resumedWant[id] = list
		}
	}

	rows := []struct {
		name string
		want map[int64]*model.EventIssueList
		read func(t *testing.T) []rawLoggedEvent
	}{
		{
			name: "GET /api/v1/issues/{key}/events",
			want: issueWant,
			read: func(t *testing.T) []rawLoggedEvent {
				return feed
			},
		},
		{
			name: "GET /api/v2/issues/{key}/events",
			want: issueWant,
			read: func(t *testing.T) []rawLoggedEvent {
				return decodeBody[struct {
					Items []rawLoggedEvent `json:"items"`
				}](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+child+"/events", nil, "alice")).Items
			},
		},
		{
			name: "GET /api/v1/artifacts/{id}/events",
			want: docWant,
			read: func(t *testing.T) []rawLoggedEvent {
				return docFeed
			},
		},
		{
			name: "GET /api/v2/artifacts/{id}/events",
			want: docWant,
			read: func(t *testing.T) []rawLoggedEvent {
				return decodeBody[struct {
					Items []rawLoggedEvent `json:"items"`
				}](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+doc.ID+"/events", nil, "alice")).Items
			},
		},
		{
			name: "GET /api/v1/events/log",
			want: globalWant,
			read: func(t *testing.T) []rawLoggedEvent {
				return globalLog
			},
		},
		{
			name: "GET /api/v2/events",
			want: globalWant,
			read: func(t *testing.T) []rawLoggedEvent {
				return decodeBody[struct {
					Items []rawLoggedEvent `json:"items"`
				}](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/events", nil, "alice")).Items
			},
		},
		{
			name: "GET /ws/live resumed replay",
			want: resumedWant,
			read: func(t *testing.T) []rawLoggedEvent {
				client := rig.dial(t, withBearer("agent-token"))
				subscribeEvents(t, client, "resumed", &resumeAfter)
				head := eventHead(t, rig.database)
				var replayed []rawLoggedEvent
				for id := resumeAfter; id < head; {
					var event rawLoggedEvent
					frame := eventFeedEvent(t, client, "resumed")
					if err := json.Unmarshal(frame.Event, &event); err != nil {
						t.Fatalf("decode replayed event %s: %v", frame.Event, err)
					}
					id, _ = rawLoggedEventHead(t, event)
					replayed = append(replayed, event)
				}
				return replayed
			},
		},
		{
			name: "loadCommentCreatedEvent targeted mention reread",
			want: map[int64]*model.EventIssueList{byType["comment.created"][0]: beforeEdit},
			read: func(t *testing.T) []rawLoggedEvent {
				stored, err := rig.served.loadComment(ctx, rig.database.Pool, comment.ID)
				if err != nil {
					t.Fatalf("load comment: %v", err)
				}
				created, err := rig.served.loadCommentCreatedEvent(ctx, rig.database.Pool, stored)
				if err != nil {
					t.Fatalf("load comment.created event: %v", err)
				}
				encoded, err := json.Marshal(created)
				if err != nil {
					t.Fatalf("encode reread event: %v", err)
				}
				var raw rawLoggedEvent
				if err := json.Unmarshal(encoded, &raw); err != nil {
					t.Fatalf("decode reread event: %v", err)
				}
				return []rawLoggedEvent{raw}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			checkIssueLists(t, row.name, row.read(t), row.want)
		})
	}

	t.Run("GET /ws/live live delivery", func(t *testing.T) {
		headBefore := eventHead(t, rig.database)
		client := rig.dial(t, withBearer("agent-token"))
		subscribeEvents(t, client, "live", &headBefore)
		sentLive := createThreadComment(t, handler, child, map[string]any{"body": "A live comment."}, "alice")
		headAfter := eventHead(t, rig.database)
		var live []rawLoggedEvent
		liveComment := int64(0)
		for id := headBefore; id < headAfter; {
			var event rawLoggedEvent
			frame := eventFeedEvent(t, client, "live")
			if err := json.Unmarshal(frame.Event, &event); err != nil {
				t.Fatalf("decode live event %s: %v", frame.Event, err)
			}
			var kind string
			id, kind = rawLoggedEventHead(t, event)
			var payload struct {
				ID string `json:"id"`
			}
			if kind == "comment.created" && json.Unmarshal(event["payload"], &payload) == nil && payload.ID == sentLive.ID {
				liveComment = id
			}
			live = append(live, event)
		}
		if liveComment == 0 {
			t.Fatalf("live socket delivered no comment.created for %s", sentLive.ID)
		}
		checkIssueLists(t, "GET /ws/live live delivery", live, map[int64]*model.EventIssueList{
			liveComment: afterPriorityEdit,
		})
	})
}
