//go:build testhooks

package testserver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue/embedqueuetest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type postReader struct {
	Method, pattern string
	Posts           readPost
	Read            func(t *testing.T, rig *ReleaseOneRig, id string) any
}

func (reader postReader) Name() string {
	return strings.TrimSpace(reader.Method + " " + reader.pattern)
}

type readPost struct {
	Moved storetest.MessageShape
	Write func(t *testing.T, rig *ReleaseOneRig) string
}

var (
	issuePosts = readPost{storetest.ShapeIssueMessage, func(t *testing.T, rig *ReleaseOneRig) string {
		return rig.untargetedMessage(t)
	}}
	messagePosts = readPost{storetest.ShapeIssueMessage, func(t *testing.T, rig *ReleaseOneRig) string {
		message := rig.AnsweredID(t, "an issue message to s-alpha", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
			"body": apitest.InventoryBody("An issue message to s-alpha"), "target": "session:s-alpha", "delivery": "steer",
		}))
		rig.Sent(t, message)
		return message
	}}
	directPosts = readPost{storetest.ShapeDirectFollowUp, func(t *testing.T, rig *ReleaseOneRig) string {
		root := rig.Direct(t, "s-alpha", "steer")
		rig.Sent(t, root)
		rig.Answered(t, "s-alpha's reply", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+root+"/reply", apitest.SessionAnswer("s-alpha", "The direct post, answered")))
		return root
	}}
	broadcastCopies = readPost{storetest.ShapeBroadcast, func(t *testing.T, rig *ReleaseOneRig) string {
		copies := rig.BroadcastTo(t, "v1")
		rig.Sent(t, copies...)
		return copies[0]
	}}
	documentPosts = readPost{"", func(t *testing.T, rig *ReleaseOneRig) string {
		return rig.AnsweredID(t, "a document comment", rig.Alice(t, http.MethodPost, "/api/v1/artifacts/"+rig.Document+"/comments", map[string]any{"body": apitest.InventoryBody("A document comment")}))
	}}
	editedPosts = readPost{storetest.ShapeEdited, func(t *testing.T, rig *ReleaseOneRig) string {
		message := rig.untargetedMessage(t)
		rig.Answered(t, "the post's edit", rig.Alice(t, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": apitest.InventoryBody("An edited post")}))
		return message
	}}
	pinnedPosts = readPost{storetest.ShapePinned, func(t *testing.T, rig *ReleaseOneRig) string {
		message := rig.untargetedMessage(t)
		held := apitest.DecodeBody[core.MarkV2ForTest](t, rig.Alice(t, http.MethodGet, "/api/v2/me/marks/issue/"+rig.Issue, nil))
		pinned := []string{"pinned_items:comment:" + message}
		if held.PinnedItems != nil {
			pinned = append(slices.Clone(*held.PinnedItems), pinned...)
		}
		rig.Answered(t, "the post's pin", rig.Alice(t, http.MethodPatch, "/api/v2/me/marks/issue/"+rig.Issue, map[string]any{
			"pinned_items": pinned,
		}))
		return message
	}}
	rolePosts = readPost{storetest.ShapeKeptExpiry, func(t *testing.T, rig *ReleaseOneRig) string {
		comment := rig.Comment(t, "role:"+apitest.ReleaseOneRole)
		rig.Sent(t, comment)
		return comment
	}}
	threadPosts = readPost{storetest.ShapeReplyToAReply, func(t *testing.T, rig *ReleaseOneRig) string {
		root := rig.untargetedMessage(t)
		rig.Answered(t, "s-alpha's reply", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
			map[string]any{"body": apitest.InventoryBody("A session's reply in the thread"), "reply_to": root, "actor": apitest.SessionActorOf("s-alpha")}))
		return root
	}}
)

var PostReaders = []postReader{
	{http.MethodGet, "/api/v1/agents/{session_id}/messages", directPosts, readPath("/api/v1/agents/s-alpha/messages")},
	{http.MethodGet, "/api/v2/agents/{session_id}/messages", directPosts, readPath("/api/v2/agents/s-alpha/messages")},
	{http.MethodGet, "/api/v1/agents/{session_id}/comments", directPosts, readPath("/api/v1/agents/s-alpha/comments")},
	{http.MethodGet, "/api/v2/agents/{session_id}/comments", directPosts, readPath("/api/v2/agents/s-alpha/comments")},
	{http.MethodGet, "/api/v1/artifacts/{id}/comments", documentPosts, readOnDocument("/api/v1/artifacts/%s/comments")},
	{http.MethodGet, "/api/v2/artifacts/{id}/comments", documentPosts, readOnDocument("/api/v2/artifacts/%s/comments")},
	{http.MethodGet, "/api/v1/broadcasts", broadcastCopies, readBroadcastCounting("/api/v1/broadcasts")},
	{http.MethodGet, "/api/v2/broadcasts", broadcastCopies, readBroadcastCounting("/api/v2/broadcasts")},
	{http.MethodGet, "/api/v1/broadcasts/{id}", broadcastCopies, readBroadcastOf("/api/v1/broadcasts/")},
	{http.MethodGet, "/api/v2/broadcasts/{id}", broadcastCopies, readBroadcastOf("/api/v2/broadcasts/")},
	{http.MethodGet, "/api/v1/comments/{id}", issuePosts, readByID("/api/v1/comments/%s", "")},
	{http.MethodGet, "/api/v1/comments/{id}/blocks", issuePosts, readByID("/api/v1/comments/%s/blocks", "")},
	{http.MethodGet, "/api/v1/comments/{id}/followers", issuePosts, readByID("/api/v1/comments/%s/followers", "")},
	{http.MethodGet, "/api/v1/comments/{id}/history", editedPosts, readByID("/api/v1/comments/%s/history", "")},
	{http.MethodGet, "/api/v2/comments/{id}", issuePosts, readByID("/api/v2/comments/%s", "")},
	{http.MethodGet, "/api/v2/comments/{id}/body", issuePosts, readByID("/api/v2/comments/%s/body", "body")},
	{http.MethodGet, "/api/v2/comments/{id}/corrections", editedPosts, readByID("/api/v2/comments/%s/corrections", "")},
	{http.MethodGet, "/api/v2/comments/{id}/followers", issuePosts, readByID("/api/v2/comments/%s/followers", "")},
	{http.MethodGet, "/api/v1/issues/{key}/comments", issuePosts, readIssue("/api/v1/issues/%s/comments")},
	{http.MethodGet, "/api/v2/issues/{key}/comments", issuePosts, readIssue("/api/v2/issues/%s/comments")},
	{http.MethodGet, "/api/v1/issues/{key}/messages", messagePosts, readIssue("/api/v1/issues/%s/messages")},
	{http.MethodGet, "/api/v2/issues/{key}/messages", messagePosts, readIssue("/api/v2/issues/%s/messages")},
	{http.MethodGet, "/api/v1/issues/{key}/messages/{id}", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		return rig.Read(t, "/api/v1/issues/"+rig.Issue+"/messages/"+id)
	}},
	{http.MethodGet, "/api/v1/me/replies", directPosts, readPath("/api/v1/me/replies?kind=agent")},
	{http.MethodGet, "/api/v1/messages/{id}", issuePosts, readByID("/api/v1/messages/%s", "")},
	{http.MethodGet, "/api/v1/messages/{id}/blocks", issuePosts, readByID("/api/v1/messages/%s/blocks", "")},
	{http.MethodGet, "/api/v1/messages/{id}/history", editedPosts, readByID("/api/v1/messages/%s/history", "")},
	{http.MethodGet, "/api/v2/messages/{id}", issuePosts, readByID("/api/v2/messages/%s", "")},
	{http.MethodGet, "/api/v2/messages/{id}/corrections", editedPosts, readByID("/api/v2/messages/%s/corrections", "")},
	{"", "sessionanswers", directPosts, readPath("/api/v1/agents/s-alpha/answers")},
	{"", "agents_known", directPosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		known := apitest.DecodeAs[api.KnownSessionsForTest](t, rig.Read(t, "/api/v1/agents/known?id=s-alpha"))
		if slices.ContainsFunc(known.Sessions, func(session core.KnownSessionForTest) bool { return session.SessionID == "s-alpha" }) {
			return map[string]any{"id": id}
		}
		return known
	}},
	{"", "state", pinnedPosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		read := apitest.ReadNaming(t, rig.Read(t, "/api/v1/me/state"), id, "pinned_items:comment:"+id)
		return apitest.ReadNaming(t, read, id, "pinned_items:message:"+id)
	}},
	{"", "unread_replies", directPosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		var reply string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select id::text from comments where reply_to = $1 and author->>'kind' = 'session' order by created_at, id limit 1`, id).Scan(&reply); err != nil {
			t.Fatalf("read the post's session reply: %v", err)
		}
		unread := func() int {
			return apitest.DecodeAs[core.UserAgentStatesForTest](t, rig.Read(t, "/api/v1/me/agents/state"))["s-alpha"].UnreadReplies
		}
		before := unread()
		rig.Answered(t, "the post's reply read by id", rig.Alice(t, http.MethodPut, "/api/v1/me/agents/s-alpha/state",
			map[string]any{"read_replies": []string{reply}}))
		if after := unread(); before-after == 1 {
			return map[string]any{"id": id}
		}
		return map[string]any{"unread before": before, "after": unread()}
	}},
	{"", "replies", directPosts, readPath("/api/v2/me/threads?kind=agent&state=inbox")},
	{"", "thread_pages", issuePosts, readIssue("/api/v1/issues/%s/comments?order=activity&limit=100")},
	{"", "thread_logins", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		rig.Answered(t, "bob's reply in the post's thread", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
			map[string]any{"body": apitest.InventoryBody("A reply in the post's thread"), "reply_to": id}, "bob"))
		return rig.Read(t, "/api/v1/me/replies?kind=reply")
	}},
	{"", "issue_collaborators", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		return apitest.ReadNaming(t, rig.Read(t, "/api/v1/issues/"+rig.Issue+"/collaborators"), id, "alice")
	}},
	{"", "suggestion_outcomes", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		if _, err := api.SuggestionOutcomePassForTest(context.Background(), rig.Database.Pool, events.NewHorizon(rig.Database.Pool), *api.NewSuggestionScheduleForTest(api.SuggestionScheduleFieldsForTest{Page: api.SuggestionOutcomePageForTest})); err != nil {
			t.Fatalf("the suggestion outcome pass: %v", err)
		}
		return rig.Read(t, "/api/v2/comments/"+id)
	}},
	{"", "write_recipients", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		reply := rig.AnsweredID(t, "bob's reply in the post's thread", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
			map[string]any{"body": apitest.InventoryBody("A reply whose recipients are read"), "reply_to": id}, "bob"))
		event := model.Event{}
		var actor, payload []byte
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select type, issue_key, actor, payload from events where type = 'comment.created' and payload->>'id' = $1`, reply,
		).Scan(&event.Type, &event.IssueKey, &actor, &payload); err != nil {
			t.Fatalf("read the reply's event: %v", err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode the reply's actor: %v", err)
		}
		if err := json.Unmarshal(payload, &event.Payload); err != nil {
			t.Fatalf("decode the reply's payload: %v", err)
		}
		recipients := []model.WriteRecipient{}
		if err := api.ServerAddRecordedWriteRecipientsForTest(rig.Served, context.Background(), event, func(item model.WriteRecipient) {
			recipients = append(recipients, item)
		}); err != nil {
			t.Fatalf("read the reply's recipients: %v", err)
		}
		if slices.ContainsFunc(recipients, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == "alice" }) {
			return map[string]any{"id": id}
		}
		return recipients
	}},
	{"", "write_advice", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		return apitest.DecodeBody[map[string]any](t, rig.Answered(t, "a session's reply in the post's thread", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
			map[string]any{"body": apitest.InventoryBody("A session's reply"), "reply_to": id, "actor": apitest.SessionActorOf("s-alpha")})))
	}},
	{"", "related_terms", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		rig.baseEditOfAMovedPost(t, id, "The heliotrope cartographers convene at the estuary.")
		return rig.Read(t, "/api/v1/projects/REL/related?text="+strings.ReplaceAll(rig.bodyOf(t, id), " ", "+"))
	}},
	{"", "search", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		rig.drainSearchItems(t)
		return apitest.SearchHitsAsComment(rig.Read(t, apitest.SearchPhraseTarget(rig.bodyOf(t, id))), id)
	}},
	{"", "search items", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		rig.drainSearchItems(t)
		var kinds []string
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select coalesce(array_agg(kind order by kind), '{}') from search_items where id = $1`, id).Scan(&kinds); err != nil {
			t.Fatalf("read the post's search items: %v", err)
		}
		if slices.Equal(kinds, []string{"comment"}) {
			return map[string]any{"id": id}
		}
		return kinds
	}},
	{"", "project_scope", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		project, _, err := api.CommentProjectForTest(context.Background(), rig.Database.Pool, id)
		if err != nil {
			t.Fatalf("resolve the post's project: %v", err)
		}
		if project == "REL" {
			return map[string]any{"id": id}
		}
		return project
	}},
	{"", "post_history", editedPosts, readByID("/api/v1/comments/%s/history", "")},
	{"", "outbox/lookups.go", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		reply := rig.AnsweredID(t, "a reply in the post's thread", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
			map[string]any{"body": apitest.InventoryBody("A reply the outbox publishes"), "reply_to": id}))
		return rig.publishedAbout(t, reply)
	}},
	{"", "keptMessageAttempts", rolePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		return rig.expireKeptCopy(t, id)
	}},
	{"", "the publisher's routing", threadPosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		reply := rig.AnsweredID(t, "a person's reply in the post's thread", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
			map[string]any{"body": apitest.InventoryBody("A person's reply the publisher routes"), "reply_to": id}))
		return rig.publishedAboutOn(t, reply, contracts.LegacyAgentSubject("s-alpha"))
	}},
	{"", "textversions", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		rig.Answered(t, "the post's edit", rig.Alice(t, http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": apitest.InventoryBody("An issue post, edited")}))
		if err := textversions.FillToHorizon(context.Background(), rig.Database, events.NewHorizon(rig.Database.Pool), versions.HeadForm); err != nil {
			t.Fatalf("the keyword fill: %v", err)
		}
		var kinds []string
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select coalesce(array_agg(distinct kind order by kind), '{}') from search_text_versions where id = $1`, id).Scan(&kinds); err != nil {
			t.Fatalf("read the post's text versions: %v", err)
		}
		if slices.Equal(kinds, []string{"comment"}) {
			return map[string]any{"id": id}
		}
		return kinds
	}},
	{"", "embedqueue", issuePosts, func(t *testing.T, rig *ReleaseOneRig, id string) any {
		embedder := &apitest.FakeEmbedder{}
		WindowOwedOwners(t, (*api.ServerDepsForTest(rig.Served)))
		coverSearch(t, rig, embedder)
		apitest.ProcessAllPending(t, rig.Database, embedder)
		var windows, embedded int
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select count(*), count(*) filter (where embedded_hash = content_hash and model = $2)
			from embeddings where kind = 'comment_block' and starts_with(id, 'comment/' || $1 || '#')
		`, id, embedder.Identity()).Scan(&windows, &embedded); err != nil {
			t.Fatalf("read the post's windows: %v", err)
		}
		if windows > 0 && embedded == windows {
			return map[string]any{"id": id}
		}
		return map[string]int{"windows": windows, "embedded": embedded}
	}},
}

func coverSearch(t *testing.T, rig *ReleaseOneRig, embedder *apitest.FakeEmbedder) {
	t.Helper()
	embedqueuetest.ApplySearchUpkeep(t, rig.Database)
	deps, release := embedqueuetest.HeldSearchQueue(t, embedqueue.Deps{Store: rig.Database, Embedder: embedder})
	defer release()
	if err := embedqueue.Cover(context.Background(), deps); err != nil {
		t.Fatalf("the coverage pass: %v", err)
	}
}

func (rig *ReleaseOneRig) CommentFields(t *testing.T, id string) map[string]any {
	t.Helper()
	response := rig.Alice(t, http.MethodGet, "/api/v2/comments/"+id, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("post %s has no comment: GET /api/v2/comments/%s answered %d %s", id, id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]any](t, response)
}

func (rig *ReleaseOneRig) Read(t *testing.T, path string) any {
	t.Helper()
	return apitest.DecodeBody[any](t, rig.Answered(t, "GET "+path, rig.Alice(t, http.MethodGet, path, nil)))
}

func readPath(path string) func(*testing.T, *ReleaseOneRig, string) any {
	return func(t *testing.T, rig *ReleaseOneRig, _ string) any { return rig.Read(t, path) }
}

func readIssue(format string) func(*testing.T, *ReleaseOneRig, string) any {
	return func(t *testing.T, rig *ReleaseOneRig, _ string) any {
		return rig.Read(t, fmt.Sprintf(format, rig.Issue))
	}
}

func readOnDocument(format string) func(*testing.T, *ReleaseOneRig, string) any {
	return func(t *testing.T, rig *ReleaseOneRig, _ string) any {
		return rig.Read(t, fmt.Sprintf(format, rig.Document))
	}
}

func readByID(format, field string) func(*testing.T, *ReleaseOneRig, string) any {
	return func(t *testing.T, rig *ReleaseOneRig, id string) any {
		answer := rig.Read(t, fmt.Sprintf(format, id))
		read := map[string]any{"id": id, "answer": answer}
		if object, ok := answer.(map[string]any); ok && field != "" {
			read[field] = object[field]
		}
		return read
	}
}

func readBroadcastOf(prefix string) func(*testing.T, *ReleaseOneRig, string) any {
	return func(t *testing.T, rig *ReleaseOneRig, id string) any {
		return rig.Read(t, prefix+rig.broadcastOf(t, id))
	}
}

func readBroadcastCounting(path string) func(*testing.T, *ReleaseOneRig, string) any {
	return func(t *testing.T, rig *ReleaseOneRig, id string) any {
		broadcast := rig.broadcastOf(t, id)
		var copies int
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select count(*) from comments where broadcast_id = $1::uuid`, broadcast).Scan(&copies); err != nil {
			t.Fatalf("count the copies of broadcast %s: %v", broadcast, err)
		}
		listed := rig.Read(t, path)
		counted := false
		apitest.WalkJSON(listed, func(value any) {
			summary, ok := value.(map[string]any)
			counted = counted || ok && summary["id"] == broadcast && summary["recipients"] == float64(copies)
		})
		if counted {
			return map[string]any{"id": id}
		}
		return listed
	}
}

func (rig *ReleaseOneRig) broadcastOf(t *testing.T, id string) string {
	t.Helper()
	broadcast, _ := rig.CommentFields(t, id)["broadcast_id"].(string)
	if broadcast == "" {
		t.Fatalf("the copy %s names no broadcast", id)
	}
	return broadcast
}

func (rig *ReleaseOneRig) bodyOf(t *testing.T, id string) string {
	t.Helper()
	body, _ := rig.CommentFields(t, id)["body"].(string)
	return body
}

func (rig *ReleaseOneRig) publishedAbout(t *testing.T, id string) []map[string]any {
	t.Helper()
	return rig.publishedAboutOn(t, id, "")
}

func (rig *ReleaseOneRig) publishedAboutOn(t *testing.T, id, topic string) []map[string]any {
	t.Helper()
	return testwait.Until(t, "the outbox to publish an event about "+id+" on "+cmp.Or(topic, "any topic"), func() ([]map[string]any, bool) {
		rig.published.Mu.Lock()
		items := slices.Clone(rig.published.Items)
		rig.published.Mu.Unlock()
		var payloads []map[string]any
		for _, item := range items {
			if topic != "" && item.Topic != topic {
				continue
			}
			var event struct {
				Payload map[string]any `json:"payload"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
				t.Fatalf("decode the envelope published to %s: %v", item.Topic, err)
			}
			if event.Payload["id"] == id || event.Payload["comment_id"] == id {
				payloads = append(payloads, event.Payload)
			}
		}
		return payloads, len(payloads) > 0
	})
}

func (rig *ReleaseOneRig) expireKeptCopy(t *testing.T, id string) any {
	t.Helper()
	ctx := context.Background()
	target := "role:" + apitest.ReleaseOneRole
	envelope := "kept-" + uuid.NewString()
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: id}
	var attempt int
	if _, moved := rig.moved.ShapeOf(id); moved {
		post.Kind = listenerwire.DispatchPostMessage
		if err := rig.Database.Pool.QueryRow(ctx, `
			insert `+apitest.BaseWriteMarker+` into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
			select $1::uuid, coalesce(max(attempt), 0) + 1, 'steer', '', $2, 'queued', '{"kind":"user","id":"alice"}'::jsonb
			from message_deliveries where message_id = $1::uuid
			returning attempt`, id, envelope).Scan(&attempt); err != nil {
			t.Fatalf("queue a kept attempt of the moved post %s as a base process does: %v", id, err)
		}
	} else if err := rig.Database.Pool.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
		select $1::uuid, $2, coalesce(max(attempt), 0) + 1, 'steer', $3, 'queued'
		from comment_deliveries where comment_id = $1::uuid and target = $2
		returning attempt`, id, target, envelope).Scan(&attempt); err != nil {
		t.Fatalf("queue a kept attempt of the post %s: %v", id, err)
	}
	key := bus.PublishDedupePrefix + uuid.NewString()
	copied, err := json.Marshal(contracts.Envelope{
		EventID: envelope, Source: "dispatch", SourceEventID: bus.DispatchPostEventID(post),
		Topic: contracts.RoleTopicPrefix + apitest.ReleaseOneRole, DedupeKey: key, IssuedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the kept copy: %v", err)
	}
	kept := rig.keptLanes.Store(bus.KeptRoleSubject(apitest.ReleaseOneRole), bus.KeptMsgID(key, apitest.ReleaseOneRole), copied)
	notice, err := json.Marshal(bus.KeptCopyExpiry{
		EventID: envelope, SourceEventID: bus.DispatchPostEventID(post), Role: apitest.ReleaseOneRole,
		Attempt: bus.KeptCopyAttempt(kept.MsgID, key, apitest.ReleaseOneRole), DedupeKey: key, Sequence: kept.Sequence,
		KeptAt: kept.Time.UnixMilli(), DroppedAt: kept.Time.Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the expiry notice: %v", err)
	}
	rig.keptLanes.Store(bus.KeptExpiredSubject(apitest.ReleaseOneRole), bus.KeptExpiryMsgID(apitest.ReleaseOneRole, kept.Sequence), notice)
	rig.Answered(t, "a comment that wakes the outbox", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments",
		map[string]any{"body": apitest.InventoryBody("A comment that wakes the outbox")}))
	type keptAttempt struct {
		State           string
		Error, Envelope *string
		Receipts        int
	}
	settled := testwait.Until(t, "the expiry pass to settle attempt "+strconv.Itoa(attempt)+" of "+id, func() (keptAttempt, bool) {
		var read keptAttempt
		if err := rig.Database.Pool.QueryRow(ctx, `
			select d.state, d.error, d.envelope_id,
			       (select count(*) from events e where e.type = 'comment.delivery' and e.payload->>'comment_id' = $1
			          and e.payload->>'target' = $2 and (e.payload->>'attempt')::int = $3 and e.payload->>'state' = 'failed')
			from comment_deliveries d where d.comment_id = $1::uuid and d.target = $2 and d.attempt = $3
		`, id, target, attempt).Scan(&read.State, &read.Error, &read.Envelope, &read.Receipts); err != nil {
			t.Fatalf("read attempt %d of %s: %v", attempt, id, err)
		}
		return read, read.State != "queued"
	})
	if settled.State == model.DeliveryStateFailed && settled.Envelope == nil && settled.Error != nil &&
		*settled.Error == model.KeptDeliveryExpiredError(false) && settled.Receipts == 1 {
		return map[string]any{"id": id}
	}
	return settled
}
