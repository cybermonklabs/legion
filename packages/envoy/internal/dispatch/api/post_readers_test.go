package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// postReader is one reader of a post or its attempts: a GET route, by its method and pattern as
// the route table serves it, or a background reader, whose method is empty and whose pattern
// names it. posts is the kind of post it reads, and read answers what the reader gives for the
// post id on rig.
type postReader struct {
	method, pattern string
	posts           readPost
	read            func(t *testing.T, rig *releaseOneRig, id string) any
}

func (reader postReader) name() string {
	return strings.TrimSpace(reader.method + " " + reader.pattern)
}

// readPost is a kind of post a reader reads: the moved shape of that kind, empty where no moved
// post is of it, and how the test writes a release-1 post of it.
type readPost struct {
	moved storetest.MessageShape
	write func(t *testing.T, rig *releaseOneRig) string
}

var (
	issuePosts = readPost{storetest.ShapeIssueMessage, func(t *testing.T, rig *releaseOneRig) string {
		return rig.untargetedMessage(t)
	}}
	directPosts = readPost{storetest.ShapeDirectFollowUp, func(t *testing.T, rig *releaseOneRig) string {
		root := rig.direct(t, "s-alpha", "steer")
		rig.sent(t, root)
		rig.answered(t, "s-alpha's reply", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply", sessionAnswer("s-alpha", "The direct post, answered")))
		return root
	}}
	broadcastCopies = readPost{storetest.ShapeBroadcast, func(t *testing.T, rig *releaseOneRig) string {
		copies := rig.broadcastTo(t, "v1")
		rig.sent(t, copies...)
		return copies[0]
	}}
	documentPosts = readPost{"", func(t *testing.T, rig *releaseOneRig) string {
		return rig.answeredID(t, "a document comment", rig.alice(t, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/comments", map[string]any{"body": inventoryBody("A document comment")}))
	}}
	editedPosts = readPost{storetest.ShapeEdited, func(t *testing.T, rig *releaseOneRig) string {
		message := rig.untargetedMessage(t)
		rig.answered(t, "the post's edit", rig.alice(t, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": inventoryBody("An edited post")}))
		return message
	}}
	pinnedPosts = readPost{storetest.ShapePinned, func(t *testing.T, rig *releaseOneRig) string {
		message := rig.untargetedMessage(t)
		rig.answered(t, "the post's pin", rig.alice(t, http.MethodPatch, "/api/v2/me/marks/issue/"+rig.issue, map[string]any{
			"pinned_items": []string{"pinned_items:comment:" + message},
		}))
		return message
	}}
	goingPosts = readPost{storetest.ShapeGoingPost, func(t *testing.T, rig *releaseOneRig) string {
		return rig.untargetedMessage(t)
	}}
	rolePosts = readPost{storetest.ShapeKeptExpiry, func(t *testing.T, rig *releaseOneRig) string {
		comment := rig.comment(t, "role:"+releaseOneRole)
		rig.sent(t, comment)
		return comment
	}}
)

// postReaders is every GET route that reads a post or its attempts, at each version it serves,
// and every background reader of a post. TestEveryReaderOfAMovedPostReadsItsComment reads a moved
// post and a release-1 post through each.
var postReaders = []postReader{
	{http.MethodGet, "/api/v1/agents/{session_id}/messages", directPosts, readPath("/api/v1/agents/s-alpha/messages")},
	{http.MethodGet, "/api/v2/agents/{session_id}/messages", directPosts, readPath("/api/v2/agents/s-alpha/messages")},
	{http.MethodGet, "/api/v1/agents/{session_id}/comments", directPosts, readPath("/api/v1/agents/s-alpha/comments")},
	{http.MethodGet, "/api/v2/agents/{session_id}/comments", directPosts, readPath("/api/v2/agents/s-alpha/comments")},
	{http.MethodGet, "/api/v1/artifacts/{id}/comments", documentPosts, readOnDocument("/api/v1/artifacts/%s/comments")},
	{http.MethodGet, "/api/v2/artifacts/{id}/comments", documentPosts, readOnDocument("/api/v2/artifacts/%s/comments")},
	{http.MethodGet, "/api/v1/broadcasts", broadcastCopies, readPath("/api/v1/broadcasts")},
	{http.MethodGet, "/api/v2/broadcasts", broadcastCopies, readPath("/api/v2/broadcasts")},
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
	{http.MethodGet, "/api/v1/issues/{key}/messages", issuePosts, readIssue("/api/v1/issues/%s/messages")},
	{http.MethodGet, "/api/v2/issues/{key}/messages", issuePosts, readIssue("/api/v2/issues/%s/messages")},
	{http.MethodGet, "/api/v1/issues/{key}/messages/{id}", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return rig.read(t, "/api/v1/issues/"+rig.issue+"/messages/"+id)
	}},
	{http.MethodGet, "/api/v1/me/replies", directPosts, readPath("/api/v1/me/replies?kind=agent")},
	{http.MethodGet, "/api/v1/messages/{id}", issuePosts, readByID("/api/v1/messages/%s", "")},
	{http.MethodGet, "/api/v1/messages/{id}/blocks", issuePosts, readByID("/api/v1/messages/%s/blocks", "")},
	{http.MethodGet, "/api/v1/messages/{id}/history", editedPosts, readByID("/api/v1/messages/%s/history", "")},
	{http.MethodGet, "/api/v2/messages/{id}", issuePosts, readByID("/api/v2/messages/%s", "")},
	{http.MethodGet, "/api/v2/messages/{id}/corrections", editedPosts, readByID("/api/v2/messages/%s/corrections", "")},
	{"", "sessionanswers", directPosts, readPath("/api/v1/agents/s-alpha/answers")},
	{"", "agents_known", directPosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		known := decodeAs[knownSessions](t, rig.read(t, "/api/v1/agents/known?id=s-alpha"))
		if slices.ContainsFunc(known.Sessions, func(session knownSession) bool { return session.SessionID == "s-alpha" }) {
			return map[string]any{"id": id}
		}
		return known
	}},
	{"", "state", pinnedPosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return readNaming(t, rig.read(t, "/api/v1/me/state"), id, "pinned_items:comment:"+id)
	}},
	{"", "unread_replies", directPosts, readPath("/api/v1/me/agents/state")},
	{"", "replies", directPosts, readPath("/api/v2/me/threads")},
	{"", "thread_pages", issuePosts, readIssue("/api/v1/issues/%s/comments?order=activity")},
	{"", "thread_logins", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.answered(t, "alice's reply in the post's thread", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A reply in the post's thread"), "reply_to": id}))
		return rig.read(t, "/api/v1/me/replies?kind=reply")
	}},
	{"", "issue_collaborators", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return readNaming(t, rig.read(t, "/api/v1/issues/"+rig.issue+"/collaborators"), id, "alice")
	}},
	{"", "going_items", goingPosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		hit := going.Hit{Kind: "comment", ID: id}
		texts, err := goingItemText(context.Background(), rig.database.Pool, []going.Hit{hit}, 4000)
		if err != nil {
			t.Fatalf("read the going hit's text: %v", err)
		}
		if text, found := texts[hit.Key()]; found {
			return map[string]any{"id": id, "body": text}
		}
		return texts
	}},
	{"", "suggestion_outcomes", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		if _, err := suggestionOutcomePass(context.Background(), rig.database.Pool, events.NewHorizon(rig.database.Pool), suggestionSchedule{page: suggestionOutcomePage}); err != nil {
			t.Fatalf("the suggestion outcome pass: %v", err)
		}
		return rig.read(t, "/api/v2/comments/"+id)
	}},
	{"", "write_recipients", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return rig.answered(t, "a reply in the post's thread", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A reply whose recipients are read"), "reply_to": id}))
	}},
	{"", "write_advice", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return rig.answered(t, "a session's reply in the post's thread", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A session's reply"), "reply_to": id, "actor": sessionActorOf("s-alpha")}))
	}},
	{"", "related_terms", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return rig.read(t, "/api/v1/projects/REL/related?text="+strings.ReplaceAll(rig.bodyOf(t, id), " ", "+"))
	}},
	{"", "project_scope", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+id, nil)
		request.SetPathValue("id", id)
		project, _, err := rig.served.projectOfMessage(context.Background(), rig.database.Pool, request)
		if err != nil {
			t.Fatalf("resolve the post's project: %v", err)
		}
		if project == "REL" {
			return map[string]any{"id": id}
		}
		return project
	}},
	{"", "post_history", editedPosts, readByID("/api/v1/comments/%s/history", "")},
	{"", "outbox/lookups.go", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		reply := rig.answeredID(t, "a reply in the post's thread", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A reply the outbox publishes"), "reply_to": id}))
		return rig.publishedAbout(t, reply)
	}},
	{"", "keptMessageAttempts", rolePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.answered(t, "the post's edit", rig.alice(t, http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": inventoryBody("A role post, edited")}))
		return rig.publishedAbout(t, id)
	}},
	{"", "the publisher's routing", directPosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.answered(t, "the post's edit", rig.alice(t, http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": inventoryBody("A direct post, edited")}))
		return rig.publishedAbout(t, id)
	}},
	{"", "textversions", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.answered(t, "the post's edit", rig.alice(t, http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": inventoryBody("An issue post, edited")}))
		if err := textversions.FillToHorizon(context.Background(), rig.database, events.NewHorizon(rig.database.Pool)); err != nil {
			t.Fatalf("the keyword fill: %v", err)
		}
		var kinds []string
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select coalesce(array_agg(distinct kind order by kind), '{}') from search_text_versions where id = $1`, id).Scan(&kinds); err != nil {
			t.Fatalf("read the post's text versions: %v", err)
		}
		if slices.Equal(kinds, []string{"comment"}) {
			return map[string]any{"id": id}
		}
		return kinds
	}},
	{"", "embedqueue", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		if err := embedqueue.Cover(context.Background(), embedqueue.Deps{Store: rig.database, Embedder: &fakeEmbedder{}}); err != nil {
			t.Fatalf("the coverage pass: %v", err)
		}
		var windows int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from embeddings where kind = 'comment_block' and starts_with(id, 'comment/' || $1 || '#')`, id).Scan(&windows); err != nil {
			t.Fatalf("read the post's windows: %v", err)
		}
		if windows > 0 {
			return map[string]any{"id": id}
		}
		return windows
	}},
}

// TestEveryPostReaderIsListed fails on each GET route that reads a post or its attempts
// (postRoutes) that postReaders leaves out, and on an entry that names a route the table does
// not serve.
func TestEveryPostReaderIsListed(t *testing.T) {
	t.Parallel()
	served := servedRoutes()
	listed := map[string]int{}
	for _, reader := range postReaders {
		if reader.method == "" {
			continue
		}
		listed[reader.name()]++
		if !served[reader.name()] {
			t.Errorf("postReaders reads %s, which the route table does not serve", reader.name())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if listed[name] > 1 {
			t.Errorf("postReaders reads %s %d times", name, listed[name])
		}
	}
	for _, route := range postRoutes(true) {
		if listed[route] == 0 {
			t.Errorf("%s reads a post or its attempts, and postReaders leaves it out", route)
		}
	}
}

// TestEveryReaderOfAMovedPostReadsItsComment reads, through each reader of postReaders, a moved
// post of the kind it reads, which the seed wrote into the message tables as a base write after
// the migration does, and a post of that kind written on this build, and holds what the reader
// gives to the comment with the post's id: the reader names the post, and each of the comment's
// fields it gives (comparedCommentFields) is the comment's.
func TestEveryReaderOfAMovedPostReadsItsComment(t *testing.T) {
	t.Parallel()
	rig := newReleaseOneRig(t)
	rig.startRelay(t)
	for _, reader := range postReaders {
		t.Run(reader.name(), func(t *testing.T) {
			posts := map[string]string{"written on this build": reader.posts.write(t, rig)}
			if reader.posts.moved != "" {
				posts["moved: "+string(reader.posts.moved)] = rig.movedPost(t, reader.posts.moved)
			}
			for _, what := range slices.Sorted(maps.Keys(posts)) {
				t.Run(what, func(t *testing.T) {
					id := posts[what]
					comment := rig.commentFields(t, id)
					requireReadAsComment(t, id, reader.read(t, rig, id), comment)
				})
			}
		})
	}
}

// comparedCommentFields are the fields of a comment a reader's answer must give as the comment
// holds them, wherever the answer gives the post with them.
var comparedCommentFields = []string{"author", "body", "created_at", "issue_key", "deleted_at"}

// commentFields is the comment of id as GET /api/v2/comments/{id} answers it to alice: what every
// reader of the post holds its answer to.
func (rig *releaseOneRig) commentFields(t *testing.T, id string) map[string]any {
	t.Helper()
	response := rig.alice(t, http.MethodGet, "/api/v2/comments/"+id, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("post %s has no comment: GET /api/v2/comments/%s answered %d %s", id, id, response.Code, response.Body.String())
	}
	return decodeBody[map[string]any](t, response)
}

// requireReadAsComment fails t unless read, what a reader gave for the post id, names the post,
// and each object of it that is the post (its id is id) gives each compared field of the comment
// as the comment holds it.
func requireReadAsComment(t *testing.T, id string, read any, comment map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode what the reader gave: %v", err)
	}
	var answer any
	if err := json.Unmarshal(encoded, &answer); err != nil {
		t.Fatalf("decode what the reader gave: %v", err)
	}
	named := false
	walkJSON(answer, func(value any) {
		object, ok := value.(map[string]any)
		if !ok {
			if value == id {
				named = true
			}
			return
		}
		if object["id"] != id {
			return
		}
		named = true
		for _, field := range comparedCommentFields {
			given, gives := object[field]
			if !gives {
				continue
			}
			if !sameField(given, comment[field]) {
				t.Errorf("the reader gives the post's %s as %v, and its comment holds %v", field, given, comment[field])
			}
		}
	})
	if !named {
		t.Errorf("the reader gave nothing of post %s: %s", id, encoded)
	}
}

// walkJSON calls visit on value and on every value inside it.
func walkJSON(value any, visit func(any)) {
	visit(value)
	switch inner := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(inner)) {
			walkJSON(inner[key], visit)
		}
	case []any:
		for _, item := range inner {
			walkJSON(item, visit)
		}
	}
}

// sameField reports whether a reader's value of a field is the comment's: equal JSON, or two
// times at the same instant however each is written.
func sameField(given, held any) bool {
	if reflect.DeepEqual(given, held) {
		return true
	}
	givenText, isText := given.(string)
	heldText, heldIsText := held.(string)
	if !isText || !heldIsText {
		return false
	}
	givenTime, err := time.Parse(time.RFC3339Nano, givenText)
	if err != nil {
		return false
	}
	heldTime, err := time.Parse(time.RFC3339Nano, heldText)
	return err == nil && givenTime.Equal(heldTime)
}

// readNaming is {"id": id} where the reader's answer holds words, which is how that answer names
// the post, and the answer itself where it does not.
func readNaming(t *testing.T, answer any, id, words string) any {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode what the reader gave: %v", err)
	}
	if strings.Contains(string(encoded), words) {
		return map[string]any{"id": id}
	}
	return answer
}

// decodeAs is answer decoded as T.
func decodeAs[T any](t *testing.T, answer any) T {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	var decoded T
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode an answer as %T: %v", decoded, err)
	}
	return decoded
}

// read is what GET path answers alice, which must be a 2xx.
func (rig *releaseOneRig) read(t *testing.T, path string) any {
	t.Helper()
	return decodeBody[any](t, rig.answered(t, "GET "+path, rig.alice(t, http.MethodGet, path, nil)))
}

// readPath reads path, whatever the post.
func readPath(path string) func(*testing.T, *releaseOneRig, string) any {
	return func(t *testing.T, rig *releaseOneRig, _ string) any { return rig.read(t, path) }
}

// readIssue reads the path format names with the rig's issue key.
func readIssue(format string) func(*testing.T, *releaseOneRig, string) any {
	return func(t *testing.T, rig *releaseOneRig, _ string) any {
		return rig.read(t, fmt.Sprintf(format, rig.issue))
	}
}

// readOnDocument reads the path format names with the rig's project document.
func readOnDocument(format string) func(*testing.T, *releaseOneRig, string) any {
	return func(t *testing.T, rig *releaseOneRig, _ string) any {
		return rig.read(t, fmt.Sprintf(format, rig.document))
	}
}

// readByID reads the path format names with the post's id: an answer about that one post, which
// names it by its id, and gives the member field of the answer as the post's own where field is
// set.
func readByID(format, field string) func(*testing.T, *releaseOneRig, string) any {
	return func(t *testing.T, rig *releaseOneRig, id string) any {
		answer := rig.read(t, fmt.Sprintf(format, id))
		read := map[string]any{"id": id, "answer": answer}
		if object, ok := answer.(map[string]any); ok && field != "" {
			read[field] = object[field]
		}
		return read
	}
}

// readBroadcastOf reads, under prefix, the broadcast whose copy the post is.
func readBroadcastOf(prefix string) func(*testing.T, *releaseOneRig, string) any {
	return func(t *testing.T, rig *releaseOneRig, id string) any {
		message := decodeAs[struct {
			BroadcastID string `json:"broadcast_id"`
		}](t, rig.read(t, "/api/v2/comments/"+id))
		if message.BroadcastID == "" {
			t.Fatalf("the copy %s names no broadcast", id)
		}
		return rig.read(t, prefix+message.BroadcastID)
	}
}

// bodyOf is the body of the post id, as its comment holds it.
func (rig *releaseOneRig) bodyOf(t *testing.T, id string) string {
	t.Helper()
	body, _ := rig.commentFields(t, id)["body"].(string)
	return body
}

// publishedAbout waits until the outbox beside the server has published an event about the post
// id, and answers each such event's payload.
func (rig *releaseOneRig) publishedAbout(t *testing.T, id string) []map[string]any {
	t.Helper()
	return testwait.Until(t, "the outbox to publish an event about "+id, func() ([]map[string]any, bool) {
		rig.published.mu.Lock()
		items := slices.Clone(rig.published.items)
		rig.published.mu.Unlock()
		var payloads []map[string]any
		for _, item := range items {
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
