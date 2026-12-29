package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
	messagePosts = readPost{storetest.ShapeIssueMessage, func(t *testing.T, rig *releaseOneRig) string {
		message := rig.answeredID(t, "an issue message to s-alpha", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
			"body": inventoryBody("An issue message to s-alpha"), "target": "session:s-alpha", "delivery": "steer",
		}))
		rig.sent(t, message)
		return message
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
		// A pin writes the issue's whole list, so it keeps the pins already there, the moved
		// post's among them.
		held := decodeBody[markV2](t, rig.alice(t, http.MethodGet, "/api/v2/me/marks/issue/"+rig.issue, nil))
		pinned := []string{"pinned_items:comment:" + message}
		if held.PinnedItems != nil {
			pinned = append(slices.Clone(*held.PinnedItems), pinned...)
		}
		rig.answered(t, "the post's pin", rig.alice(t, http.MethodPatch, "/api/v2/me/marks/issue/"+rig.issue, map[string]any{
			"pinned_items": pinned,
		}))
		return message
	}}
	rolePosts = readPost{storetest.ShapeKeptExpiry, func(t *testing.T, rig *releaseOneRig) string {
		comment := rig.comment(t, "role:"+releaseOneRole)
		rig.sent(t, comment)
		return comment
	}}
	// threadPosts are posts of the issue whose thread a session wrote in: a person's root and a
	// session's reply to it.
	threadPosts = readPost{storetest.ShapeReplyToAReply, func(t *testing.T, rig *releaseOneRig) string {
		root := rig.untargetedMessage(t)
		rig.answered(t, "s-alpha's reply", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A session's reply in the thread"), "reply_to": root, "actor": sessionActorOf("s-alpha")}))
		return root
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
	// A person's pins stay as they were written, so a moved post's marker names the message. The page
	// reads it as the comment's (web/src/features/issue/pins.ts).
	{"", "state", pinnedPosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		read := readNaming(t, rig.read(t, "/api/v1/me/state"), id, "pinned_items:comment:"+id)
		return readNaming(t, read, id, "pinned_items:message:"+id)
	}},
	// The badge counts replies and names none, so the row reads the post by its own reply: marking
	// that reply read by id takes one from s-alpha's count only where the count held it.
	{"", "unread_replies", directPosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		var reply string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select id::text from comments where reply_to = $1 and author->>'kind' = 'session' order by created_at, id limit 1`, id).Scan(&reply); err != nil {
			t.Fatalf("read the post's session reply: %v", err)
		}
		unread := func() int {
			return decodeAs[userAgentStates](t, rig.read(t, "/api/v1/me/agents/state"))["s-alpha"].UnreadReplies
		}
		before := unread()
		rig.answered(t, "the post's reply read by id", rig.alice(t, http.MethodPut, "/api/v1/me/agents/s-alpha/state",
			map[string]any{"read_replies": []string{reply}}))
		if after := unread(); before-after == 1 {
			return map[string]any{"id": id}
		}
		return map[string]any{"unread before": before, "after": unread()}
	}},
	{"", "replies", directPosts, readPath("/api/v2/me/threads?kind=agent&state=inbox")},
	{"", "thread_pages", issuePosts, readIssue("/api/v1/issues/%s/comments?order=activity&limit=100")},
	{"", "thread_logins", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.answered(t, "bob's reply in the post's thread", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A reply in the post's thread"), "reply_to": id}, "bob"))
		return rig.read(t, "/api/v1/me/replies?kind=reply")
	}},
	{"", "issue_collaborators", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return readNaming(t, rig.read(t, "/api/v1/issues/"+rig.issue+"/collaborators"), id, "alice")
	}},
	{"", "suggestion_outcomes", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		if _, err := suggestionOutcomePass(context.Background(), rig.database.Pool, events.NewHorizon(rig.database.Pool), suggestionSchedule{page: suggestionOutcomePage}); err != nil {
			t.Fatalf("the suggestion outcome pass: %v", err)
		}
		return rig.read(t, "/api/v2/comments/"+id)
	}},
	// The rig resolves no event destinations, so the row reads the recipients the reply's own
	// records name (addRecordedWriteRecipients): alice, whose Inbox holds the post's thread.
	{"", "write_recipients", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		reply := rig.answeredID(t, "bob's reply in the post's thread", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A reply whose recipients are read"), "reply_to": id}, "bob"))
		event := model.Event{}
		var actor, payload []byte
		if err := rig.database.Pool.QueryRow(context.Background(), `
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
		if err := rig.served.addRecordedWriteRecipients(context.Background(), event, func(item model.WriteRecipient) {
			recipients = append(recipients, item)
		}); err != nil {
			t.Fatalf("read the reply's recipients: %v", err)
		}
		if slices.ContainsFunc(recipients, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == "alice" }) {
			return map[string]any{"id": id}
		}
		return recipients
	}},
	{"", "write_advice", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		return decodeBody[map[string]any](t, rig.answered(t, "a session's reply in the post's thread", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A session's reply"), "reply_to": id, "actor": sessionActorOf("s-alpha")})))
	}},
	{"", "related_terms", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.baseEditOfAMovedPost(t, id, "The heliotrope cartographers convene at the estuary.")
		return rig.read(t, "/api/v1/projects/REL/related?text="+strings.ReplaceAll(rig.bodyOf(t, id), " ", "+"))
	}},
	{"", "search", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.drainSearchItems(t)
		return searchHitsAsComment(rig.read(t, searchPhraseTarget(rig.bodyOf(t, id))), id)
	}},
	{"", "search items", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.drainSearchItems(t)
		var kinds []string
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select coalesce(array_agg(kind order by kind), '{}') from search_items where id = $1`, id).Scan(&kinds); err != nil {
			t.Fatalf("read the post's search items: %v", err)
		}
		if slices.Equal(kinds, []string{"comment"}) {
			return map[string]any{"id": id}
		}
		return kinds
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
		return rig.expireKeptCopy(t, id)
	}},
	{"", "the publisher's routing", threadPosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		reply := rig.answeredID(t, "a person's reply in the post's thread", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": inventoryBody("A person's reply the publisher routes"), "reply_to": id}))
		// The reply reaches s-alpha because s-alpha wrote in the post's thread, which the
		// publisher reads off the post's comment; each of its copies names the post as reply_to.
		return rig.publishedAboutOn(t, reply, contracts.LegacyAgentSubject("s-alpha"))
	}},
	{"", "textversions", issuePosts, func(t *testing.T, rig *releaseOneRig, id string) any {
		rig.answered(t, "the post's edit", rig.alice(t, http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": inventoryBody("An issue post, edited")}))
		if err := textversions.FillToHorizon(context.Background(), rig.database, events.NewHorizon(rig.database.Pool), versions.HeadForm); err != nil {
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
		embedder := &fakeEmbedder{}
		windowOwedOwners(t, rig.served.deps)
		if err := embedqueue.Cover(context.Background(), embedqueue.Deps{Store: rig.database, Embedder: embedder}); err != nil {
			t.Fatalf("the coverage pass: %v", err)
		}
		processAllPending(t, rig.database, embedder)
		var windows, embedded int
		if err := rig.database.Pool.QueryRow(context.Background(), `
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
		return rig.read(t, prefix+rig.broadcastOf(t, id))
	}
}

// readBroadcastCounting reads the broadcast list at path, whose summary of a broadcast counts its
// copies rather than naming them: it answers {"id": id} where the summary of the broadcast whose
// copy the post is counts as many recipients as the comment side holds copies of it, and the list
// where it does not.
func readBroadcastCounting(path string) func(*testing.T, *releaseOneRig, string) any {
	return func(t *testing.T, rig *releaseOneRig, id string) any {
		broadcast := rig.broadcastOf(t, id)
		var copies int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from comments where broadcast_id = $1::uuid`, broadcast).Scan(&copies); err != nil {
			t.Fatalf("count the copies of broadcast %s: %v", broadcast, err)
		}
		listed := rig.read(t, path)
		counted := false
		walkJSON(listed, func(value any) {
			summary, ok := value.(map[string]any)
			counted = counted || ok && summary["id"] == broadcast && summary["recipients"] == float64(copies)
		})
		if counted {
			return map[string]any{"id": id}
		}
		return listed
	}
}

// broadcastOf is the broadcast whose copy the post id is, as its comment names it.
func (rig *releaseOneRig) broadcastOf(t *testing.T, id string) string {
	t.Helper()
	broadcast, _ := rig.commentFields(t, id)["broadcast_id"].(string)
	if broadcast == "" {
		t.Fatalf("the copy %s names no broadcast", id)
	}
	return broadcast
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
	return rig.publishedAboutOn(t, id, "")
}

// publishedAboutOn is publishedAbout of the envelopes published on topic alone, or on any topic
// where topic is empty.
func (rig *releaseOneRig) publishedAboutOn(t *testing.T, id, topic string) []map[string]any {
	t.Helper()
	return testwait.Until(t, "the outbox to publish an event about "+id+" on "+cmp.Or(topic, "any topic"), func() ([]map[string]any, bool) {
		rig.published.mu.Lock()
		items := slices.Clone(rig.published.items)
		rig.published.mu.Unlock()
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

// expireKeptCopy ends, with no session taking it, a copy of the post's delivery to the rig's role
// that the listener's publish route kept for the role's first holder, and answers what the
// outbox's expiry pass made of the attempt the copy carried. That attempt is written queued under
// the copy's envelope with no session, as the build that sent it records a kept delivery: on the
// message side for a moved post, which a base process sent before the release, and on the comment
// side for a post of this build. The copy and its expiry notice go on the rig's stand-in stream,
// and a comment wakes the outbox, whose pass after its scan reads the notice. It answers
// {"id": id} once the attempt reads failed with the kept delivery's error and no envelope, and one
// failed comment.delivery receipt names it; and the attempt as it reads otherwise.
func (rig *releaseOneRig) expireKeptCopy(t *testing.T, id string) any {
	t.Helper()
	ctx := context.Background()
	target := "role:" + releaseOneRole
	envelope := "kept-" + uuid.NewString()
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: id}
	var attempt int
	if _, moved := rig.moved.ShapeOf(id); moved {
		post.Kind = listenerwire.DispatchPostMessage
		if err := rig.database.Pool.QueryRow(ctx, `
			insert `+baseWriteMarker+` into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
			select $1::uuid, coalesce(max(attempt), 0) + 1, 'steer', '', $2, 'queued', '{"kind":"user","id":"alice"}'::jsonb
			from message_deliveries where message_id = $1::uuid
			returning attempt`, id, envelope).Scan(&attempt); err != nil {
			t.Fatalf("queue a kept attempt of the moved post %s as a base process does: %v", id, err)
		}
	} else if err := rig.database.Pool.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
		select $1::uuid, $2, coalesce(max(attempt), 0) + 1, 'steer', $3, 'queued'
		from comment_deliveries where comment_id = $1::uuid and target = $2
		returning attempt`, id, target, envelope).Scan(&attempt); err != nil {
		t.Fatalf("queue a kept attempt of the post %s: %v", id, err)
	}
	key := bus.PublishDedupePrefix + uuid.NewString()
	copied, err := json.Marshal(contracts.Envelope{
		EventID: envelope, Source: "dispatch", SourceEventID: bus.DispatchPostEventID(post),
		Topic: contracts.RoleTopicPrefix + releaseOneRole, DedupeKey: key, IssuedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the kept copy: %v", err)
	}
	kept := rig.keptLanes.store(bus.KeptRoleSubject(releaseOneRole), bus.KeptMsgID(key, releaseOneRole), copied)
	notice, err := json.Marshal(bus.KeptCopyExpiry{
		EventID: envelope, SourceEventID: bus.DispatchPostEventID(post), Role: releaseOneRole,
		Attempt: bus.KeptCopyAttempt(kept.MsgID, key, releaseOneRole), DedupeKey: key, Sequence: kept.Sequence,
		KeptAt: kept.Time.UnixMilli(), DroppedAt: kept.Time.Add(time.Hour).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the expiry notice: %v", err)
	}
	rig.keptLanes.store(bus.KeptExpiredSubject(releaseOneRole), bus.KeptExpiryMsgID(releaseOneRole, kept.Sequence), notice)
	rig.answered(t, "a comment that wakes the outbox", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": inventoryBody("A comment that wakes the outbox")}))
	type keptAttempt struct {
		State           string
		Error, Envelope *string
		Receipts        int
	}
	settled := testwait.Until(t, "the expiry pass to settle attempt "+strconv.Itoa(attempt)+" of "+id, func() (keptAttempt, bool) {
		var read keptAttempt
		if err := rig.database.Pool.QueryRow(ctx, `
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

// keptLaneStandIn is the notification stream as the outbox's expiry pass reads it
// (outbox.KeptLaneReader): the messages stored on it, in the one sequence a stream numbers them
// by. No lane of it has been drained.
type keptLaneStandIn struct {
	mu     sync.Mutex
	stored []bus.StoredMessage
}

// store stores data on subject under msgID, and answers the message as the stream holds it.
func (s *keptLaneStandIn) store(subject, msgID string, data []byte) bus.StoredMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored := bus.StoredMessage{Sequence: uint64(len(s.stored) + 1), Subject: subject, Time: time.Now(), Data: data, MsgID: msgID}
	s.stored = append(s.stored, stored)
	return stored
}

func (s *keptLaneStandIn) NextStoredMessage(_ context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, stored := range s.stored {
		wildcard, isWildcard := strings.CutSuffix(subject, ">")
		if stored.Sequence >= seq && (stored.Subject == subject || isWildcard && strings.HasPrefix(stored.Subject, wildcard)) {
			return stored, nil
		}
	}
	return bus.StoredMessage{}, natsgo.ErrMsgNotFound
}

func (s *keptLaneStandIn) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	stored, err := s.NextStoredMessage(ctx, subject, after+1)
	return stored, searched, err
}

func (s *keptLaneStandIn) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, nil
}

func (s *keptLaneStandIn) StreamID(context.Context) (string, error) { return "release-one-stream", nil }
