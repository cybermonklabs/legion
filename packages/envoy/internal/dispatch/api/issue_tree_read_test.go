package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func treeTestSender(t *testing.T, handler http.Handler) apitest.TreeSend {
	t.Helper()
	return func(method, path string, body any, session string) apitest.TreeAnswer {
		var response *httptest.ResponseRecorder
		if upload, ok := body.(apitest.TreeUpload); ok {
			response = multipartRequest(t, handler, path, map[string]string{"name": upload.Name}, upload.Name, upload.ContentType, upload.Content, "alice")
		} else if session == "" {
			response = dispatchRequest(t, handler, method, path, body, "alice")
		} else {
			response = sessionRequest(t, handler, method, path, apitest.TreeActorBody(t, body, session))
		}
		return apitest.TreeAnswer{Status: response.Code, Header: response.Header(), Body: response.Body.Bytes()}
	}
}

func treeFixture(t *testing.T) (apitest.TreeFixture, http.Handler, *store.Store, apitest.TreeSend) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	return apitest.SeedTreeFixture(t, database.Pool, send), handler, database, send
}

func TestUnswitchedTreeUsesExistingSources(t *testing.T) {
	t.Parallel()
	f, _, database, send := treeFixture(t)
	paths := []string{"/api/v1/issues/" + f.Issue, "/api/v1/artifacts/" + f.Spec + "/text", "/api/v1/artifacts/" + f.Spec + "/versions/1", "/api/v1/issues/" + f.Issue + "/comments"}
	before := make([]apitest.TreeAnswer, len(paths))
	for i, path := range paths {
		before[i] = send(http.MethodGet, path, nil, "")
	}
	answer := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, "")
	apitest.CheckTreeFixture(t, f, answer)
	for i, path := range paths {
		after := send(http.MethodGet, path, nil, "")
		if before[i].Status != after.Status || !bytes.Equal(before[i].Body, after.Body) {
			t.Errorf("existing read changed after tree read: %s", path)
		}
	}
	var tables bool
	if err := database.Pool.QueryRow(context.Background(), `select to_regclass('issue_trees') is not null or to_regclass('document_rooms') is not null`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables {
		t.Error("tree read requires no synthetic issue room or owner switch")
	}
}

func TestTreeSkeletonPreservesStoreIDsAndRoles(t *testing.T) {
	t.Parallel()
	f, handler, _, send := treeFixture(t)
	read := apitest.CheckTreeFixture(t, f, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, ""))
	var checked bool
	for _, tuple := range read.Tuples {
		if tuple.Kind == "serves" && tuple.From.ID != "same" && tuple.To.ID == f.SpecKey+"#r1" {
			checked = true
		}
		if tuple.From.Kind == "block" && !strings.Contains(tuple.From.ID, "#") {
			t.Errorf("tuple endpoints use store ids: %+v", tuple)
		}
	}
	if !checked {
		t.Error("stored serves tuple between returned store ids is missing")
	}
	response := treesRequest(t, handler, "/api/v1/issues/"+f.Issue+"/tree", true)
	withTrees := apitest.TreeJSON(t, apitest.TreeAnswer{Status: response.Code, Body: response.Body.Bytes()})
	for _, node := range withTrees.Nodes {
		if node.Text != "" && len(node.TextTree) == 0 {
			t.Errorf("text_tree missing for %s:%s", node.Kind, node.ID)
		}
		if text, expected := f.Texts[node.ID]; expected {
			mode := pmdoc.DisplayLatest
			if node.Kind == "comment" || node.Kind == "message" {
				mode = pmdoc.DisplayBody
			}
			want := pmdoc.DisplayJSON(text, mode)
			if !bytes.Equal(sameShape(t, json.RawMessage(node.TextTree)), sameShape(t, want)) {
				t.Errorf("exact source text_tree for %s:%s differs", node.Kind, node.ID)
			}
		}
	}
	if bytes.Contains(send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, "").Body, []byte(`"text_tree"`)) {
		t.Error("bare tree read carries display trees")
	}
}

func TestTreeConversationParentPrecedence(t *testing.T) {
	t.Parallel()
	f, _, _, send := treeFixture(t)
	apitest.CheckTreeFixture(t, f, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, ""))
	// The tree chooses a comment's parent from the facts the write keeps: answers before reply_to
	// before ask_id. Each receipt shows those facts; the shared loader keeps its existing order
	// for other reads.
	write := func(body map[string]any) model.Comment {
		t.Helper()
		answer := send(http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", body, "")
		var comment model.Comment
		if err := json.Unmarshal(answer.Body, &comment); err != nil || answer.Status != http.StatusCreated {
			t.Fatalf("reply fixture %v: %v: %d %s", body, err, answer.Status, answer.Body)
		}
		return comment
	}
	first := apitest.TreeComment(t, send, f.Issue, "Another head.")
	parent := write(map[string]any{"body": "First reply", "reply_to": first})
	child := write(map[string]any{"body": "Reply to reply", "reply_to": parent.ID})
	if child.ReplyTo == nil || *child.ReplyTo != first || child.Answers == nil || *child.Answers != parent.ID {
		t.Fatalf("the write keeps the thread head in reply_to and the answered reply in answers: %+v", child)
	}
	inThread := write(map[string]any{"body": "A reply in the question's thread", "reply_to": f.AskComment})
	if inThread.ReplyTo != nil || inThread.AskID == nil || *inThread.AskID != f.Answered || inThread.Answers == nil || *inThread.Answers != f.AskComment {
		t.Fatalf("the write keeps the ask in ask_id and the answered comment in answers: %+v", inThread)
	}
	// No stored comment holds reply_to and ask_id together: the route refuses the pair.
	both := send(http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{"body": "Both", "reply_to": first, "ask_id": f.Answered}, "")
	if both.Status != http.StatusBadRequest || !bytes.Contains(both.Body, []byte(`"INVALID_COMMENT"`)) {
		t.Fatalf("reply_to beside ask_id: %d %s, want 400 INVALID_COMMENT", both.Status, both.Body)
	}
	read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, ""))
	for _, want := range []struct {
		what, id, parent string
	}{
		{"answers before reply_to", child.ID, parent.ID},
		{"answers before ask_id", inThread.ID, f.AskComment},
	} {
		found := false
		for _, node := range read.Nodes {
			if node.ID == want.id {
				found = true
				if node.Parent == nil || node.Parent.Kind != "comment" || node.Parent.ID != want.parent || node.RepliesToBlock != nil {
					t.Errorf("%s: parent %+v, replies_to_block %+v; want comment %s and no block", want.what, node.Parent, node.RepliesToBlock, want.parent)
				}
			}
		}
		if !found {
			t.Errorf("%s: conversation reply %s missing", want.what, want.id)
		}
	}
	t.Run("agent-comment-on-returned-text-is-context", func(t *testing.T) {
		posted := send(http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{"body": "An agent's note on returned text.", "anchor": map[string]any{"artifact": f.Spec, "quote": "Keep the whole answer."}}, "tree-agent")
		var comment model.Comment
		if err := json.Unmarshal(posted.Body, &comment); err != nil || posted.Status != http.StatusCreated {
			t.Fatalf("context comment fixture: %v: %d %s", err, posted.Status, posted.Body)
		}
		read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, ""))
		found := false
		for _, node := range read.Nodes {
			if node.ID == comment.ID {
				found = true
				if node.Role != "context" || node.Text != "An agent's note on returned text." || node.Parent != nil {
					t.Errorf("comment on returned text without a human participant: %+v", node)
				}
			}
		}
		if !found {
			t.Error("comment on returned text without a human participant was omitted")
		}
	})
}

// The batched classifier retains standing relations and latest values, including malformed
// tuple-writer errors. SQL seeds corrupt writers and fact combinations the write routes refuse.
func TestTreeAskVoicesMatchCurrentFacts(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	b := &issueTreeBuilder{s: served, ctx: context.Background(), key: "VOICE-1"}
	state := func(id, kind, toKind, value string, asserted bool) {
		t.Helper()
		seedExec(t, database, "ask voice "+id, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('ask', $1, $2, $3, $4, now(), '{"kind":"user","id":"alice"}', 0, $5)`,
			id, kind, toKind, value, asserted)
	}
	resolution := func(kind, actor, reason string) string {
		t.Helper()
		raw, err := json.Marshal(model.AskResolution{Kind: kind, Actor: model.Actor{Kind: actor, ID: "writer"}, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	note := resolution(model.AskResolutionDeclined, "user", "  Keep it.\n")
	state("person-answer", graphstore.TupleAnsweredBy, graphstore.KindSession, "agent", true)
	state("person-answer", graphstore.TupleAnsweredBy, graphstore.KindPerson, "alice", true)
	state("resolved-person-answer", graphstore.TupleAnswerState, graphstore.KindValue, asks.StateResolved, true)
	state("resolved-person-answer", graphstore.TupleAnsweredBy, graphstore.KindPerson, "alice", true)
	state("resolved-person-answer", graphstore.TupleResolution, graphstore.KindValue, resolution(model.AskResolutionDeclined, "session", ""), true)
	state("retracted-answer", graphstore.TupleAnsweredBy, graphstore.KindPerson, "alice", true)
	state("retracted-answer", graphstore.TupleAnsweredBy, graphstore.KindPerson, "alice", false)
	state("value-answer", graphstore.TupleAnsweredBy, graphstore.KindValue, "alice", true)
	state("person-note", graphstore.TupleResolution, graphstore.KindValue, note, true)
	state("blank-note", graphstore.TupleResolution, graphstore.KindValue, resolution(model.AskResolutionDeclined, "user", " \t\n"), true)
	state("agent-note", graphstore.TupleResolution, graphstore.KindValue, resolution(model.AskResolutionDeclined, "session", "Keep it."), true)
	state("other-resolution", graphstore.TupleResolution, graphstore.KindValue, resolution("other", "user", "Keep it."), true)
	state("retracted-note", graphstore.TupleResolution, graphstore.KindValue, note, true)
	state("retracted-note", graphstore.TupleResolution, graphstore.KindValue, note, false)
	state("replaced-note", graphstore.TupleResolution, graphstore.KindValue, note, true)
	state("replaced-note", graphstore.TupleResolution, graphstore.KindValue, "{}", true)
	corrupt := func(id string) {
		t.Helper()
		seedExec(t, database, "malformed tuple writer "+id, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('ask', $1, 'answered_by', 'person', 'alice', now(), '[]', 0, true)`, id)
	}
	corrupt("person-question")
	corrupt("person-comment")
	var comments []model.Comment
	var questions []treeAsk
	var want []model.Comment
	for _, test := range []struct {
		id                         string
		personQuestion, personPost bool
		voiced                     bool
	}{
		{"person-question", true, false, true},
		{"person-comment", false, true, true},
		{"open", false, false, false},
		{"person-answer", false, false, true},
		{"resolved-person-answer", false, false, true},
		{"retracted-answer", false, false, false},
		{"value-answer", false, false, false},
		{"person-note", false, false, true},
		{"blank-note", false, false, false},
		{"agent-note", false, false, false},
		{"other-resolution", false, false, false},
		{"retracted-note", false, false, false},
		{"replaced-note", false, false, false},
	} {
		id := test.id
		author, poster := model.Actor{Kind: "session", ID: "agent"}, model.Actor{Kind: "session", ID: "agent"}
		if test.personQuestion {
			author.Kind = "user"
		}
		if test.personPost {
			poster.Kind = "user"
		}
		comment := model.Comment{ID: "comment-" + id, AskID: &id, Author: poster}
		comments, questions = append(comments, comment), append(questions, treeAsk{id: id, author: author})
		if test.voiced {
			want = append(want, comment)
		}
	}
	got, err := b.conversationComments(comments, questions)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("current ask voices: got %v, want %v: %v", got, want, err)
	}
	t.Run("malformed-resolution-is-refused", func(t *testing.T) {
		state("bad-resolution", graphstore.TupleResolution, graphstore.KindValue, "not JSON", true)
		id := "bad-resolution"
		_, err := b.conversationComments(
			[]model.Comment{{ID: "comment-" + id, AskID: &id, Author: model.Actor{Kind: "session", ID: "agent"}}},
			[]treeAsk{{id: id, author: model.Actor{Kind: "session", ID: "agent"}}})
		if !errors.Is(err, asks.ErrNodeAnswerUnreadable) {
			t.Fatalf("malformed resolution must fail with ErrNodeAnswerUnreadable: %v", err)
		}
	})
	// Validate all relation writers even when one asserted far end already names a person.
	corrupt("person-answer")
	_, singleErr := graphstore.CurrentOut(b.ctx, database.Pool, graphstore.KindAsk, "person-answer", []string{graphstore.TupleAnsweredBy})
	if singleErr == nil {
		t.Fatal("the individual reader accepted a malformed tuple writer")
	}
	_, err = b.conversationComments(comments, questions)
	var writerError *json.UnmarshalTypeError
	if !errors.As(err, &writerError) {
		t.Fatalf("batched tuple reader must reject a malformed writer: %v", err)
	}
}

func TestTreeExcludesWorkflowSubtrees(t *testing.T) {
	t.Parallel()
	f, _, _, send := treeFixture(t)
	workflow := apitest.TreeWorkflow(t, send, f.Issue)
	claim := send(http.MethodPost, "/api/v1/issues/"+f.Issue+"/claim", map[string]any{}, "tree-agent")
	if claim.Status != http.StatusOK {
		t.Fatalf("claim fixture: %d %s", claim.Status, claim.Body)
	}
	status := send(http.MethodPost, "/api/v1/issues/"+f.Issue+"/status-change", map[string]any{"status": "in_progress"}, "")
	if status.Status != http.StatusOK {
		t.Fatalf("status fixture: %d %s", status.Status, status.Body)
	}
	answer := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, "")
	apitest.CheckTreeFixture(t, f, answer)
	for _, id := range workflow {
		if bytes.Contains(answer.Body, []byte(id)) {
			t.Errorf("workflow subtree excluded: %s leaked", id)
		}
	}
}

func TestTreeHidesInvisibleParents(t *testing.T) {
	t.Parallel()
	f, handler, database, send := treeFixture(t)
	deleted := send(http.MethodDelete, "/api/v1/comments/"+f.Head, nil, "")
	if deleted.Status != http.StatusOK && deleted.Status != http.StatusNoContent {
		t.Fatalf("delete parent fixture: %d %s", deleted.Status, deleted.Body)
	}
	answer := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, "")
	read := apitest.TreeJSON(t, answer)
	found := false
	for _, node := range read.Nodes {
		if node.ID == f.BlockReply {
			found = true
			if node.Parent == nil || node.Parent.Kind != "comment" || node.Parent.ID != f.Head || node.RepliesToBlock != nil {
				t.Errorf("reply under a deleted comment: parent %+v, replies_to_block %+v; want comment %s and no block", node.Parent, node.RepliesToBlock, f.Head)
			}
		}
	}
	if !found {
		t.Fatal("reply below removed block was lost")
	}
	if bytes.Contains(answer.Body, []byte("comment/"+f.Head+"#b1")) {
		t.Error("invisible parent leaked an identity, marker, count or position")
	}
	// A context node never imports its own parent as another context node: the context set is
	// exactly the fixture's.
	apitest.CheckTreeContexts(t, f.Contexts, read)
	t.Run("hidden-parent-visible-grandparent", func(t *testing.T) {
		issue := createSpecIssue(t, handler, "RUONE", ":::::callout{#outer}\nVisible grandparent.\n\n::::callout{#hidden}\nHidden parent.\n\n:::requirement{#child}\nVisible child.\n:::\n::::\n:::::\n")
		document := readDecisionDocument(t, database, issue.Key, "spec")
		if _, err := database.Pool.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'block' and id = $1`, document.refKey+"#hidden"); err != nil {
			t.Fatal(err)
		}
		answer := send(http.MethodGet, "/api/v1/issues/"+issue.Key+"/tree", nil, "")
		read := apitest.TreeJSON(t, answer)
		found := false
		for _, node := range read.Nodes {
			if node.ID == document.refKey+"#child" {
				found = true
				if node.Parent == nil || node.Parent.ID != document.refKey+"#outer" {
					t.Errorf("nearest visible ancestor must be the grandparent, not the issue: %+v", node.Parent)
				}
			}
		}
		if !found {
			t.Error("visible child under hidden parent was lost")
		}
		// Nothing of the hidden block is answered: not its store id, not its id within the
		// document, not its words inside the grandparent's text.
		for _, leaked := range []string{document.refKey + "#hidden", "{#hidden}", "Hidden parent."} {
			if bytes.Contains(answer.Body, []byte(leaked)) {
				t.Errorf("hidden parent leaked %q: %s", leaked, answer.Body)
			}
		}
		apitest.CheckTreeContexts(t, nil, read)
	})
}

func TestTreeNodeAndCommentPagesAreComplete(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	served.deps.TreePageNodes = 7
	send := treeTestSender(t, handler)
	issue := createInteractionIssue(t, handler, "PAGING", "Two independent cursors", ":::requirement{#only}\nA requirement.\n:::\n")
	ids, made := apitest.SeedTreeComments(t, send, issue.Key, 450)
	seen := map[string]bool{}
	before := ""
	for window := range 3 {
		var pageIDs []string
		cursor := ""
		var following *string
		var pages []model.IssueTreeRead
		for {
			query := url.Values{}
			if before != "" {
				query.Set("comments_before", before)
			}
			if cursor != "" {
				query.Set("cursor", cursor)
			}
			answer := send(http.MethodGet, "/api/v1/issues/"+issue.Key+"/tree?"+query.Encode(), nil, "")
			read := apitest.TreeJSON(t, answer)
			pages = append(pages, read)
			if len(read.Nodes) > 7 || len(answer.Body) > contracts.TreePageMaxBytes {
				t.Fatalf("independent page caps: nodes=%d bytes=%d", len(read.Nodes), len(answer.Body))
			}
			if following == nil {
				following = read.CommentsBefore
			} else if read.CommentsBefore == nil || *following != *read.CommentsBefore {
				t.Error("node cursor changed comments_before")
			}
			for _, node := range read.Nodes {
				if node.Kind != "comment" || node.Role != "tree" {
					continue
				}
				if seen[node.ID] {
					t.Fatalf("comment returned twice: %s", node.ID)
				}
				seen[node.ID] = true
				pageIDs = append(pageIDs, node.ID)
			}
			if read.Cursor == nil {
				if read.Remaining != nil {
					t.Error("remaining without a cursor")
				}
				break
			}
			if read.Remaining == nil || *read.Remaining <= 0 {
				t.Fatal("remaining must be positive and visible")
			}
			position, valid := parseTreeCursor(*read.Cursor)
			if !valid || position.Before != before {
				t.Error("node cursor carries the same comments_before")
			}
			cursor = *read.Cursor
		}
		left := 0
		for index := len(pages) - 1; index >= 0; index-- {
			if pages[index].Remaining != nil && *pages[index].Remaining != left {
				t.Fatalf("exact visible remaining: got %d, want %d", *pages[index].Remaining, left)
			}
			left += len(pages[index].Nodes)
		}
		if window > 0 {
			// The next comment page retains its comments' parent as context: the issue, once,
			// on the first node page, and named as the parent of every comment of the page.
			held := 0
			for index, page := range pages {
				for _, node := range page.Nodes {
					switch {
					case node.Kind == "issue" && node.ID == issue.Key:
						held++
						if node.Role != "context" || index != 0 {
							t.Errorf("next page retains parent context: comment page %d answers the issue as %s on node page %d", window+1, node.Role, index+1)
						}
					case node.Kind == "comment" && (node.Parent == nil || node.Parent.Kind != "issue" || node.Parent.ID != issue.Key):
						t.Errorf("next page retains parent context: comment page %d names %+v as the parent of %s", window+1, node.Parent, node.ID)
					}
				}
			}
			if held != 1 {
				t.Errorf("next page retains parent context: comment page %d answers the issue %d times, want once", window+1, held)
			}
		}
		low, high := max(0, 450-(window+1)*200), 450-window*200
		slices.Sort(pageIDs)
		if members := slices.Sorted(slices.Values(ids[low:high])); !reflect.DeepEqual(pageIDs, members) {
			t.Fatalf("newest 200 creation/id window %d: got %v, want %v", window, pageIDs, members)
		}
		if low == 0 {
			if following != nil {
				t.Error("last comment cursor is not null")
			}
			break
		}
		want := apitest.TreePagePosition(made[low], ids[low])
		if following == nil || *following != want {
			t.Fatalf("comments_before oldest: got %v, want %s", following, want)
		}
		before = *following
	}
	if len(seen) != len(ids) {
		t.Errorf("complete comment census: got %d, want %d", len(seen), len(ids))
	}
}

// TestTreeCommentWindowsBreakEqualTimesByID reads an issue's comments window after window as GET
// /api/v1/issues/{key}/tree reads them: each read parses its query as the route does
// (parseIssueTreeQuery), the first with no comments_before and each later one with the
// comments_before the window before it answered, and takes its window (treeCommentWindowOf) of
// the comments in the order readOwnerComments loads them, by created_at and then id. The comment
// writer gives every comment a time of its own, so the comments that share a time are built here:
// comment i, the ith oldest, is made at i/2 seconds, two to a time, the lower id first. With two
// pages of contracts.TreeCommentPageSize, 200, and 51 comments more, 451, each cut between two
// windows falls inside such a pair; with two pages and 50 more, 450, between two pairs.
//
// If treeCommentPosition.olderThan compared made_at alone, cut-inside-a-pair fails and
// cut-between-pairs passes. Window 0 ends at comment 251, whose pair mate, comment 250, has the
// same time and the lower id: by made_at alone it is not older than that comments_before, so
// window 1 holds comments 50 to 249 and window 2 comments 0 to 49. Then "window 1 is not comments
// 51 to 250" and "window 2 is not comments 0 to 50" fail, "comment 250 ... is in no window, want
// window 1" and "comment 50 ... is in window 1, want window 2" fail, and the census fails with
// comment 250 lost. No comment is returned twice, and each comments_before still names the oldest
// comment its window returned. cut-between-pairs holds the opposite fault: a comparison that took
// an equal made_at for older would return the cut comment and its larger-id mate again in the
// window after theirs.
func TestTreeCommentWindowsBreakEqualTimesByID(t *testing.T) {
	t.Parallel()
	size := contracts.TreeCommentPageSize
	for _, fixture := range []struct {
		name  string
		count int
		// inside is whether each cut falls inside a pair, the cut comment's mate the one before
		// it, of the lower id; else the cut comment's mate is the one after it, of the larger id.
		inside bool
	}{
		{"cut-inside-a-pair", 2*size + 51, true},
		{"cut-between-pairs", 2*size + 50, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			comments := make([]model.Comment, fixture.count)
			indexOf := make(map[string]int, fixture.count)
			for index := range comments {
				comments[index] = model.Comment{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1), CreatedAt: base.Add(time.Duration(index/2) * time.Second)}
				indexOf[comments[index].ID] = index
			}
			// windowOf is the window each comment was returned in, by its id.
			windowOf := map[string]int{}
			query := url.Values{}
			for window := 0; ; window++ {
				asked, err := parseIssueTreeQuery(query, model.Actor{Kind: "user", ID: "alice"})
				if err != nil {
					t.Fatalf("window %d: the route refuses the comments_before the window before it answered: %v", window, err)
				}
				read, err := treeCommentWindowOf("TIES-1", comments, asked)
				if err != nil {
					t.Fatalf("window %d: %v", window, err)
				}
				low, high := max(0, fixture.count-(window+1)*size), fixture.count-window*size
				held := map[int]bool{}
				for _, comment := range read.comments {
					if earlier, returned := windowOf[comment.ID]; returned {
						t.Errorf("comment %d returned twice: in window %d and in window %d", indexOf[comment.ID], earlier, window)
						continue
					}
					windowOf[comment.ID] = window
					held[indexOf[comment.ID]] = true
				}
				var missing, extra []int
				for index := low; index < high; index++ {
					if !held[index] {
						missing = append(missing, index)
					}
				}
				for index := range held {
					if index < low || index >= high {
						extra = append(extra, index)
					}
				}
				if len(missing) > 0 || len(extra) > 0 {
					slices.Sort(extra)
					t.Errorf("window %d is not comments %d to %d: it misses %v and adds %v", window, low, high-1, missing, extra)
				}
				if low == 0 {
					if read.next != nil {
						t.Errorf("window %d holds the oldest comment and answers comments_before %s, want none", window, read.next)
					}
					break
				}
				if len(read.comments) == 0 {
					t.Fatalf("window %d holds no comment", window)
				}
				// The oldest comment the window returned, by made_at and then id, found here rather
				// than by olderThan, the order under test.
				oldest := read.comments[0]
				for _, comment := range read.comments[1:] {
					if order := comment.CreatedAt.Compare(oldest.CreatedAt); order < 0 || (order == 0 && comment.ID < oldest.ID) {
						oldest = comment
					}
				}
				if read.next == nil {
					t.Fatalf("window %d answers no comments_before, want %s: the oldest comment it returned, comment %d", window, commentPosition(oldest), indexOf[oldest.ID])
				}
				if !read.next.madeAt.Equal(oldest.CreatedAt) || read.next.id != oldest.ID {
					t.Errorf("window %d answers comments_before %s, want %s: the oldest comment it returned, comment %d", window, read.next, commentPosition(oldest), indexOf[oldest.ID])
				}
				query = url.Values{"comments_before": {read.next.String()}}
			}
			if len(windowOf) != len(comments) {
				var lost []int
				for index, comment := range comments {
					if _, returned := windowOf[comment.ID]; !returned {
						lost = append(lost, index)
					}
				}
				t.Errorf("the windows returned %d of the %d comments: lost %v", len(windowOf), len(comments), lost)
			}
			// At each cut, the comment that shares the cut comment's time stands where the id puts
			// it: with the larger id in the cut comment's window, with the lower id in the next one.
			for window := 0; fixture.count-(window+1)*size > 0; window++ {
				low := fixture.count - (window+1)*size
				mate, side, want := low+1, "larger", window
				if fixture.inside {
					mate, side, want = low-1, "lower", window+1
				}
				if !comments[mate].CreatedAt.Equal(comments[low].CreatedAt) {
					t.Fatalf("the fixture's cut at comment %d no longer has its mate at comment %d: the page size moved the cut", low, mate)
				}
				got := "no window"
				if in, returned := windowOf[comments[mate].ID]; returned {
					got = fmt.Sprintf("window %d", in)
				}
				if got != fmt.Sprintf("window %d", want) {
					t.Errorf("comment %d, made at the time of comment %d where window %d ends, with the %s id, is in %s, want window %d: the id breaks the tie", mate, low, window, side, got, want)
				}
			}
		})
	}
}

// TestTreePageByteLimitIncludesContext walks real HTTP pages of a real legacy owner whose tuples
// name a context node. The Verification document holds four blocks whose JSON takes about 500,000
// bytes each, so no page holds all four; a person's comment on it makes the document a context
// node, and every one of its blocks has part_of and in_document tuples to it. Every page stays
// within the bound, its context included, holds each context it names, and ends only before a
// node that would not fit beside it.
func TestTreePageByteLimitIncludesContext(t *testing.T) {
	t.Parallel()
	t.Run("remaining-at-byte-bound", testTreePageRemainingAroundTheByteBound)
	t.Run("context-owed-past-refusal", testTreeContextOwedPastARefusalArrivesWithItsTuple)
	t.Run("full-continuation", testTreeFullContinuation)
	t.Run("continuation-cost", testTreeContinuationCost)
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	request := func(method, path string, body any, status int) apitest.TreeAnswer {
		t.Helper()
		answer := send(method, path, body, "")
		if answer.Status != status {
			t.Fatalf("fixture %s %s: status %d, want %d: %.500s", method, path, answer.Status, status, answer.Body)
		}
		return answer
	}
	request(http.MethodPost, "/api/v1/projects", map[string]any{"key": "BOUND", "name": "Byte-bounded pages"}, http.StatusCreated)
	created := request(http.MethodPost, "/api/v1/issues", map[string]any{"project": "BOUND", "title": "Byte-bounded pages", "spec": ":::requirement{#r1}\nSmall.\n:::\n", "force": true}, http.StatusCreated)
	key, spec := apitest.TreeCreatedIssue(t, created)
	var verification strings.Builder
	blocks := []string{"a", "b", "c", "d"}
	for _, id := range blocks {
		fmt.Fprintf(&verification, ":::callout{#%s}\nBlock %s.\n\n%s\n:::\n\n", id, id, strings.Repeat("\"", 250_000))
	}
	// Escaped quotes exceed the JSON request limit, so the document upload route carries them.
	uploaded := apitest.TreeUploadedDocument(t, send, key, "verification.md", verification.String())
	document := apitest.TreeRefKey(t, database.Pool, uploaded)
	anchor := map[string]any{"artifact": uploaded, "quote": "Block a."}
	posted := apitest.TreeComment(t, send, key, "About block a.", map[string]any{"anchor": anchor})
	want := []string{"issue:" + key, "comment:" + posted, "block:" + apitest.TreeRefKey(t, database.Pool, spec) + "#r1"}
	for _, id := range blocks {
		want = append(want, "block:"+document+"#"+id)
	}
	var pages []model.IssueTreeRead
	cursor := ""
	for len(pages) <= len(want) {
		path := "/api/v1/issues/" + key + "/tree"
		if cursor != "" {
			path += "?" + url.Values{"cursor": {cursor}}.Encode()
		}
		answer := send(http.MethodGet, path, nil, "")
		read := apitest.TreeJSON(t, answer)
		if len(answer.Body) > contracts.TreePageMaxBytes || answer.Body[len(answer.Body)-1] != '\n' {
			t.Fatalf("byte-cap includes context, tuples and newline: page %d is %d bytes", len(pages)+1, len(answer.Body))
		}
		pages = append(pages, read)
		if read.Cursor == nil {
			break
		}
		cursor = *read.Cursor
	}
	if len(pages) < 2 || pages[len(pages)-1].Cursor != nil {
		t.Fatalf("no page holds all four blocks, and the walk ends: %d pages", len(pages))
	}
	var got []string
	tree := map[string]bool{}
	for _, page := range pages {
		for _, node := range page.Nodes {
			if node.Role == "tree" {
				got = append(got, node.Kind+":"+node.ID)
				tree[node.Kind+":"+node.ID] = true
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("complete stable node pages: got %v, want %v", got, want)
	}
	// Each context stands on the first page that names it, at a tuple's far end or as a parent.
	answered, laterReference := map[string]int{}, false
	for index, page := range pages {
		for _, node := range page.Nodes {
			if node.Role == "context" {
				if earlier, held := answered[node.Kind+":"+node.ID]; held {
					t.Errorf("context answered twice: %s on pages %d and %d", node.ID, earlier+1, index+1)
				}
				answered[node.Kind+":"+node.ID] = index
			}
		}
		named := func(kind, id string) {
			key := kind + ":" + id
			if tree[key] {
				return
			}
			at, held := answered[key]
			if !held {
				t.Errorf("context must be on first tuple-reference page: page %d names %s", index+1, key)
			}
			if held && at < index && key == "artifact:"+document {
				laterReference = true
			}
		}
		for _, tuple := range page.Tuples {
			named(tuple.To.Kind, tuple.To.ID)
		}
		for _, node := range page.Nodes {
			if node.Parent != nil {
				named(node.Parent.Kind, node.Parent.ID)
			}
		}
	}
	if _, held := answered["artifact:"+document]; !held || !laterReference {
		t.Fatalf("the fixture's context-bearing tuples: the document is answered %t, and named by a later page's tuple %t", held, laterReference)
	}
	for index, page := range pages {
		left := 0
		for _, later := range pages[index+1:] {
			left += len(later.Nodes)
		}
		if (page.Remaining == nil) != (index == len(pages)-1) || (page.Remaining != nil && *page.Remaining != left) {
			t.Errorf("exact remaining counts the context still to come: page %d answers %v, want %d", index+1, page.Remaining, left)
		}
		if index == len(pages)-1 {
			continue
		}
		// The page ends before the next page's first node only because that node, with its
		// tuples and the context it brings, does not fit: even with no cursor and no remaining,
		// the page holding it passes the bound.
		next := pages[index+1]
		first := next.Nodes[0]
		with := page
		with.Nodes = append(slices.Clone(page.Nodes), first)
		with.Tuples = slices.Clone(page.Tuples)
		brings := map[string]bool{}
		if first.Parent != nil {
			brings[first.Parent.Kind+":"+first.Parent.ID] = true
		}
		for _, tuple := range next.Tuples {
			if tuple.From.Kind == first.Kind && tuple.From.ID == first.ID {
				with.Tuples = append(with.Tuples, tuple)
				brings[tuple.To.Kind+":"+tuple.To.ID] = true
			}
		}
		for _, node := range next.Nodes {
			if node.Role == "context" && brings[node.Kind+":"+node.ID] {
				with.Nodes = append(with.Nodes, node)
			}
		}
		with.Cursor, with.Remaining = nil, nil
		var body bytes.Buffer
		if err := json.NewEncoder(&body).Encode(with); err != nil {
			t.Fatal(err)
		}
		if body.Len() <= contracts.TreePageMaxBytes {
			t.Errorf("page %d ends before %s:%s, which fits beside it in %d bytes", index+1, first.Kind, first.ID, body.Len())
		}
	}
}

// TestTreePageWriterCountsContextBytes drives the page writer over a walk built by hand, whose
// one context is large enough to decide where a page ends.
func TestTreePageWriterCountsContextBytes(t *testing.T) {
	t.Parallel()
	// Each large text is below the stored Markdown limit; the contexts and tuples decide the cut.
	contextID := refs.Target{Kind: "artifact", ID: "BOUND/notes-md"}
	node := func(id, text string) model.IssueTreeNode {
		node := treeHandNode("block", id, "tree", text)
		node.Supertag = "requirement"
		return node
	}
	walk := treeHandWalk("BOUND-1",
		[]model.IssueTreeNode{node("BOUND/spec#a", strings.Repeat("\"", 450_000)), node("BOUND/spec#b", strings.Repeat("\"", 450_000)), node("BOUND/spec#c", "Last.")},
		[][]refs.Target{{contextID}, {contextID}, nil},
		[][]model.IssueTreeTuple{{{Kind: "in_document", From: model.IssueTreeEnd{Kind: "block", ID: "BOUND/spec#a"}, To: model.IssueTreeEnd{Kind: "artifact", ID: contextID.ID}}}, nil, nil},
		map[refs.Target]model.IssueTreeNode{contextID: treeHandNode("artifact", contextID.ID, "context", strings.Repeat("\"", 150_000))},
		map[refs.Target][]model.IssueTreeTuple{})
	first := treeHandPage(t, walk, nil, contracts.TreePageMaxNodes)
	read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: first.Code, Body: first.Body.Bytes()})
	if len(first.Body.Bytes()) > 2_000_000 || first.Body.Bytes()[first.Body.Len()-1] != '\n' {
		t.Fatal("byte-cap includes context, tuples and newline")
	}
	if len(read.Nodes) != 2 || read.Nodes[0].ID != "BOUND/spec#a" || read.Nodes[1].ID != contextID.ID || read.Cursor == nil {
		t.Fatalf("context must be on first tuple-reference page: %+v", read.Nodes)
	}
	position, ok := parseTreeCursor(*read.Cursor)
	if !ok || position.ID != "BOUND/spec#b" {
		t.Fatalf("page ends before the next node: %+v", position)
	}
	if read.Remaining == nil || *read.Remaining != 2 {
		t.Errorf("exact remaining excludes placed context: %v", read.Remaining)
	}
	second := treeHandPage(t, walk, read.Cursor, contracts.TreePageMaxNodes)
	next := apitest.TreeJSON(t, apitest.TreeAnswer{Status: second.Code, Body: second.Body.Bytes()})
	if len(next.Nodes) != 2 || next.Nodes[0].ID != "BOUND/spec#b" || next.Nodes[1].ID != "BOUND/spec#c" || next.Cursor != nil {
		t.Fatalf("complete stable node pages: %+v", next.Nodes)
	}
	large := node("BOUND/spec#large", strings.Repeat("\"", 1_000_100))
	walk = treeHandWalk("BOUND-1",
		[]model.IssueTreeNode{large, node("BOUND/spec#after", "After.")},
		[][]refs.Target{nil, nil}, [][]model.IssueTreeTuple{nil, nil},
		map[refs.Target]model.IssueTreeNode{}, map[refs.Target][]model.IssueTreeTuple{})
	refusal := treeHandPage(t, walk, nil, contracts.TreePageMaxNodes)
	var refused issueTreeNodeTooLarge
	if err := json.Unmarshal(refusal.Body.Bytes(), &refused); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(large)
	if err != nil {
		t.Fatal(err)
	}
	if refusal.Code != http.StatusRequestEntityTooLarge || refused.Code != "TREE_NODE_TOO_LARGE" || refused.Node.ID != large.ID || refused.EncodedBytes != len(encoded) || refused.Bound != 2_000_000 || refused.Cursor == nil {
		t.Fatalf("oversized-node refusal: %d %s", refusal.Code, refusal.Body)
	}
}

// treeHandWalk is a walk built by hand for the page writer: its nodes in order, the context each
// names, each one's tuples, the context nodes and their own tuples.
func treeHandWalk(key string, nodes []model.IssueTreeNode, names [][]refs.Target, tuples [][]model.IssueTreeTuple, contexts map[refs.Target]model.IssueTreeNode, contextTuples map[refs.Target][]model.IssueTreeTuple) *issueTreeWalk {
	walk := &issueTreeWalk{key: key, nodes: nodes, at: make(map[refs.Target]int, len(nodes)), names: names, tuples: tuples, contexts: contexts, contextTuples: contextTuples}
	for index, node := range nodes {
		walk.at[refs.Target{Kind: node.Kind, ID: node.ID}] = index
	}
	return walk
}

// treeHandNode is a live, project-visible node alice made, of kind and id, in role, with text.
func treeHandNode(kind, id, role, text string) model.IssueTreeNode {
	return model.IssueTreeNode{Kind: kind, ID: id, Role: role, Supertag: kind, Author: []model.Actor{{Kind: "user", ID: "alice"}}, State: "live", Visibility: "project", Attributes: map[string]string{}, Text: text}
}

// treeHandTuple is the relation kind from from to to.
func treeHandTuple(kind string, from, to refs.Target) model.IssueTreeTuple {
	return model.IssueTreeTuple{Kind: kind, From: model.IssueTreeEnd{Kind: from.Kind, ID: from.ID}, To: model.IssueTreeEnd{Kind: to.Kind, ID: to.ID}}
}

// treeHandPage answers alice the page of walk cursor names, nil for the first, as GET
// /api/v1/issues/{key}/tree answers it under the node bound maxNodes.
func treeHandPage(t *testing.T, walk *issueTreeWalk, cursor *string, maxNodes int, observe ...func(int, int)) *httptest.ResponseRecorder {
	t.Helper()
	asked := treeQuery{reader: treeReaderDigest(model.Actor{Kind: "user", ID: "alice"})}
	if cursor != nil {
		position, ok := parseTreeCursor(*cursor)
		if !ok {
			t.Fatalf("a page answered a cursor no page reads: %s", *cursor)
		}
		asked.cursor = &position
	}
	answer := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+walk.key+"/tree", nil)
	served := &server{}
	planner := newTreePagePlanner(served, request.Context(), wantsDisplayTrees(request), walk, asked, maxNodes)
	if len(observe) != 0 {
		planner.onVisit = func() { observe[0](planner.states, planner.pending) }
	}
	served.writeIssueTreePage(answer, request, planner)
	return answer
}

// treeHandCursor is the node cursor names and the context it owes.
func treeHandCursor(t *testing.T, cursor *string) (string, [][2]string) {
	t.Helper()
	if cursor == nil {
		t.Fatal("no cursor")
	}
	position, ok := parseTreeCursor(*cursor)
	if !ok {
		t.Fatalf("a page answered a cursor no page reads: %s", *cursor)
	}
	return position.ID, position.Owed
}

// treeHandIDs is the ids of a page's nodes, in order.
func treeHandIDs(read model.IssueTreeRead) []string {
	ids := make([]string, len(read.Nodes))
	for index, node := range read.Nodes {
		ids[index] = node.ID
	}
	return ids
}

// testTreePageRemainingAroundTheByteBound sizes one node, with the one context only it names, to
// stand within two bytes of the byte bound on each side, on the page after a first page that holds
// document_nodes, which the page after it does not. The first page ends before the node either
// way. Where the page after holds the node, the first page's remaining counts it, its context and
// the last node; where the next read refuses it, the node and the last node alone, since no page
// answers the context. One byte of the node's text is one byte of its page, so the largest node
// the page holds makes that page the bound to the byte.
func testTreePageRemainingAroundTheByteBound(t *testing.T) {
	t.Parallel()
	notes := refs.Target{Kind: "artifact", ID: "EDGE/notes-md"}
	walkOf := func(size int) *issueTreeWalk {
		b := refs.Target{Kind: "block", ID: "EDGE/spec#b"}
		walk := treeHandWalk("EDGE-1",
			[]model.IssueTreeNode{treeHandNode("block", "EDGE/spec#a", "tree", strings.Repeat("a", 32_000)), treeHandNode("block", b.ID, "tree", strings.Repeat("w", size)), treeHandNode("block", "EDGE/spec#c", "tree", "Last.")},
			[][]refs.Target{nil, {notes}, nil},
			[][]model.IssueTreeTuple{nil, {treeHandTuple("in_document", b, notes)}, nil},
			map[refs.Target]model.IssueTreeNode{notes: treeHandNode("artifact", notes.ID, "context", "notes.md")},
			map[refs.Target][]model.IssueTreeTuple{})
		walk.first, walk.listed = true, []model.IssueTreeDocumentNode{{ArtifactID: "00000000-0000-4000-8000-000000000001", Slug: "notes-md", BlockCount: 2}}
		return walk
	}
	first := func(walk *issueTreeWalk) model.IssueTreeRead {
		t.Helper()
		answer := treeHandPage(t, walk, nil, contracts.TreePageMaxNodes)
		read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
		if node, _ := treeHandCursor(t, read.Cursor); !slices.Equal(treeHandIDs(read), []string{"EDGE/spec#a"}) || node != "EDGE/spec#b" || len(read.DocumentNodes) != 1 {
			t.Fatalf("the first page ends before the node near the bound: %v, cursor at %s", treeHandIDs(read), node)
		}
		return read
	}
	// The page after the first decides whether it holds the node; the search finds the largest
	// size it holds from the pages alone.
	holds := func(size int) bool {
		walk := walkOf(size)
		return treeHandPage(t, walk, first(walk).Cursor, contracts.TreePageMaxNodes).Code == http.StatusOK
	}
	low, high := 1_990_000, 2_000_000
	if !holds(low) || holds(high) {
		t.Fatalf("the bound lies between %d and %d bytes of text", low, high)
	}
	for high-low > 1 {
		if middle := (low + high) / 2; holds(middle) {
			low = middle
		} else {
			high = middle
		}
	}
	for size := low - 2; size <= low+2; size++ {
		walk := walkOf(size)
		page := first(walk)
		next := treeHandPage(t, walk, page.Cursor, contracts.TreePageMaxNodes)
		if size <= low {
			if page.Remaining == nil || *page.Remaining != 3 {
				t.Errorf("size %d: the first page's remaining is %v, want 3: the node, its context and the last node", size, page.Remaining)
			}
			if size == low && next.Body.Len() != contracts.TreePageMaxBytes {
				t.Errorf("the largest page that holds the node is %d bytes, want the bound %d to the byte", next.Body.Len(), contracts.TreePageMaxBytes)
			}
			read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: next.Code, Body: next.Body.Bytes()})
			if node, _ := treeHandCursor(t, read.Cursor); !slices.Equal(treeHandIDs(read), []string{"EDGE/spec#b", notes.ID}) || node != "EDGE/spec#c" || read.Remaining == nil || *read.Remaining != 1 {
				t.Errorf("size %d: the node and its context stand alone, before the last node: %v remaining %v", size, treeHandIDs(read), read.Remaining)
			}
			last := treeHandPage(t, walk, read.Cursor, contracts.TreePageMaxNodes)
			if read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: last.Code, Body: last.Body.Bytes()}); !slices.Equal(treeHandIDs(read), []string{"EDGE/spec#c"}) || read.Cursor != nil || read.Remaining != nil {
				t.Errorf("size %d: the last page: %v", size, treeHandIDs(read))
			}
			continue
		}
		if page.Remaining == nil || *page.Remaining != 2 {
			t.Errorf("size %d: the first page's remaining is %v, want 2: the refused node and the last node, not the context only it brings", size, page.Remaining)
		}
		var refused issueTreeNodeTooLarge
		if err := json.Unmarshal(next.Body.Bytes(), &refused); err != nil {
			t.Fatal(err)
		}
		if next.Code != http.StatusRequestEntityTooLarge || refused.Code != "TREE_NODE_TOO_LARGE" || refused.Node.ID != "EDGE/spec#b" {
			t.Fatalf("size %d: past the bound the next read refuses the node: %d %.300s", size, next.Code, next.Body)
		}
		if node, owed := treeHandCursor(t, refused.Cursor); node != "EDGE/spec#c" || len(owed) != 0 {
			t.Errorf("size %d: the refusal's cursor names the last node and owes nothing: %s %v", size, node, owed)
		}
		last := treeHandPage(t, walk, refused.Cursor, contracts.TreePageMaxNodes)
		if read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: last.Code, Body: last.Body.Bytes()}); !slices.Equal(treeHandIDs(read), []string{"EDGE/spec#c"}) || read.Cursor != nil || read.Remaining != nil {
			t.Errorf("size %d: the page after the refusal: %v", size, treeHandIDs(read))
		}
	}
}

// testTreeContextOwedPastARefusalArrivesWithItsTuple holds a context only a refused node names,
// and a later context whose own tuple names it. The refusal's cursor owes it, the first page's
// remaining counts it, and it arrives on the page whose context's tuple names it, beside that
// context, never answered as if a page had held it.
func testTreeContextOwedPastARefusalArrivesWithItsTuple(t *testing.T) {
	t.Parallel()
	refused, last := refs.Target{Kind: "block", ID: "OWED/spec#large"}, refs.Target{Kind: "block", ID: "OWED/spec#c"}
	only := refs.Target{Kind: "artifact", ID: "OWED/only-md"}   // named by the refused node alone
	later := refs.Target{Kind: "artifact", ID: "OWED/later-md"} // named by the last node; its tuple names only
	walk := treeHandWalk("OWED-1",
		[]model.IssueTreeNode{treeHandNode("block", "OWED/spec#a", "tree", "First."), treeHandNode("block", refused.ID, "tree", strings.Repeat("\"", 1_000_100)), treeHandNode("block", last.ID, "tree", "Last.")},
		[][]refs.Target{nil, {only}, {later}},
		[][]model.IssueTreeTuple{nil, {treeHandTuple("in_document", refused, only)}, {treeHandTuple("in_document", last, later)}},
		map[refs.Target]model.IssueTreeNode{only: treeHandNode("artifact", only.ID, "context", "only.md"), later: treeHandNode("artifact", later.ID, "context", "later.md")},
		map[refs.Target][]model.IssueTreeTuple{later: {treeHandTuple("mentions", later, only)}})
	firstAnswer := treeHandPage(t, walk, nil, contracts.TreePageMaxNodes)
	page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: firstAnswer.Code, Body: firstAnswer.Body.Bytes()})
	if node, _ := treeHandCursor(t, page.Cursor); !slices.Equal(treeHandIDs(page), []string{"OWED/spec#a"}) || node != refused.ID {
		t.Fatalf("the first page ends before the refused node: %v, cursor at %s", treeHandIDs(page), node)
	}
	if page.Remaining == nil || *page.Remaining != 4 {
		t.Errorf("the first page's remaining is %v, want 4: the refused node, the last node, its context and the context that context's tuple names", page.Remaining)
	}
	refusal := treeHandPage(t, walk, page.Cursor, contracts.TreePageMaxNodes)
	var body issueTreeNodeTooLarge
	if err := json.Unmarshal(refusal.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if refusal.Code != http.StatusRequestEntityTooLarge || body.Code != "TREE_NODE_TOO_LARGE" || body.Node.ID != refused.ID {
		t.Fatalf("the node past the byte bound is refused: %d %.300s", refusal.Code, refusal.Body)
	}
	if node, owed := treeHandCursor(t, body.Cursor); node != last.ID || !reflect.DeepEqual(owed, [][2]string{{only.Kind, only.ID}}) {
		t.Errorf("the refusal's cursor names the last node and owes the context only the refused node names: %s %v", node, owed)
	}
	finalAnswer := treeHandPage(t, walk, body.Cursor, contracts.TreePageMaxNodes)
	final := apitest.TreeJSON(t, apitest.TreeAnswer{Status: finalAnswer.Code, Body: finalAnswer.Body.Bytes()})
	if !slices.Equal(treeHandIDs(final), []string{last.ID, later.ID, only.ID}) || final.Cursor != nil || final.Remaining != nil {
		t.Errorf("the owed context arrives beside the context whose tuple names it: %v", treeHandIDs(final))
	}
	held := map[string]bool{}
	for _, node := range final.Nodes {
		held[node.Kind+":"+node.ID] = true
	}
	for _, tuple := range final.Tuples {
		if !held[tuple.To.Kind+":"+tuple.To.ID] {
			t.Errorf("context must be on first tuple-reference page: %+v", tuple)
		}
	}
	if !slices.Contains(final.Tuples, treeHandTuple("mentions", later, only)) {
		t.Errorf("the context's own tuple is answered beside it: %+v", final.Tuples)
	}
}

// testTreeFullContinuation enumerates every answer of each walk independently, including refusals.
// A page's remaining is the number of walk nodes, refused ones included, and delivered contexts
// in all the later answers, not merely the next answer.
func testTreeFullContinuation(t *testing.T) {
	type step struct {
		nodes []string
		code  string
		owed  []string
	}
	tests := []struct {
		name    string
		cap     int
		nodes   []string
		large   []string
		names   map[string][]string
		links   [][2]string
		answers []step
	}{
		{
			name: "consecutive-byte-refusals", cap: 3,
			nodes: []string{"a", "r1", "r2", "n"}, large: []string{"r1", "r2"},
			names: map[string][]string{"r1": {"c1"}, "r2": {"c2"}},
			answers: []step{
				{nodes: []string{"a"}},
				{nodes: []string{"r1"}, code: "TREE_NODE_TOO_LARGE"},
				{nodes: []string{"r2"}, code: "TREE_NODE_TOO_LARGE"},
				{nodes: []string{"n"}},
			},
		},
		{
			name: "non-immediate-byte-refusal", cap: 2,
			nodes: []string{"a", "b", "c", "d", "r", "n"}, large: []string{"r"},
			names: map[string][]string{"r": {"only"}},
			answers: []step{
				{nodes: []string{"a", "b"}}, {nodes: []string{"c", "d"}},
				{nodes: []string{"r"}, code: "TREE_NODE_TOO_LARGE"}, {nodes: []string{"n"}},
			},
		},
		{
			name: "natural-node-cap-before-byte-refusal", cap: 3,
			nodes: []string{"a", "b", "c", "r", "d"}, large: []string{"r"},
			names: map[string][]string{"r": {"only"}},
			answers: []step{
				{nodes: []string{"a", "b", "c"}},
				{nodes: []string{"r"}, code: "TREE_NODE_TOO_LARGE"}, {nodes: []string{"d"}},
			},
		},
		{
			name: "natural-node-cap-before-context-refusal", cap: 3,
			nodes: []string{"a", "b", "c", "r", "d"},
			names: map[string][]string{"r": {"c1", "c2", "c3"}},
			answers: []step{
				{nodes: []string{"a", "b", "c"}},
				{nodes: []string{"r"}, code: "TREE_NODE_CONTEXT_TOO_LARGE"}, {nodes: []string{"d"}},
			},
		},
		{
			name: "context-delivered-after-consecutive-refusals", cap: 3,
			nodes: []string{"a", "r1", "r2", "n"}, large: []string{"r1", "r2"},
			names: map[string][]string{"r1": {"c1"}, "r2": {"c2"}, "n": {"c1"}},
			answers: []step{
				{nodes: []string{"a"}},
				{nodes: []string{"r1"}, code: "TREE_NODE_TOO_LARGE", owed: []string{"c1"}},
				{nodes: []string{"r2"}, code: "TREE_NODE_TOO_LARGE", owed: []string{"c1"}},
				{nodes: []string{"n", "c1"}},
			},
		},
		{
			name: "owed-context-crosses-an-ordinary-page", cap: 3,
			nodes: []string{"a", "r", "x", "y", "n"}, large: []string{"r"},
			names: map[string][]string{"r": {"later"}, "n": {"later"}},
			answers: []step{
				{nodes: []string{"a"}},
				{nodes: []string{"r"}, code: "TREE_NODE_TOO_LARGE", owed: []string{"later"}},
				{nodes: []string{"x", "y"}, owed: []string{"later"}},
				{nodes: []string{"n", "later"}},
			},
		},
		{
			name: "early-context-brings-late-context-once", cap: 3,
			nodes: []string{"a", "b", "c", "d"},
			names: map[string][]string{"a": {"early"}, "d": {"late"}},
			links: [][2]string{{"early", "late"}},
			answers: []step{
				{nodes: []string{"a", "early", "late"}}, {nodes: []string{"b", "c", "d"}},
			},
		},
		{
			name: "context-cycle-delivered-once", cap: 3,
			nodes: []string{"a", "b", "c", "d"},
			names: map[string][]string{"a": {"early"}, "d": {"late"}},
			links: [][2]string{{"early", "late"}, {"late", "early"}},
			answers: []step{
				{nodes: []string{"a", "early", "late"}}, {nodes: []string{"b", "c", "d"}},
			},
		},
		{
			name: "byte-refusal-precedes-context-refusal", cap: 2,
			nodes: []string{"a", "r", "n"}, large: []string{"r"},
			names: map[string][]string{"r": {"c1", "c2"}},
			answers: []step{
				{nodes: []string{"a"}},
				{nodes: []string{"r"}, code: "TREE_NODE_TOO_LARGE"}, {nodes: []string{"n"}},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			nodeID := func(name string) string { return "FULL/spec#" + name }
			contextID := func(name string) string { return "FULL/" + name }
			contextTarget := func(name string) refs.Target {
				return refs.Target{Kind: "artifact", ID: contextID(name)}
			}
			nodes := make([]model.IssueTreeNode, len(test.nodes))
			names := make([][]refs.Target, len(nodes))
			tuples := make([][]model.IssueTreeTuple, len(nodes))
			contexts := map[refs.Target]model.IssueTreeNode{}
			for index, name := range test.nodes {
				text := "A short node."
				if slices.Contains(test.large, name) {
					text = strings.Repeat("\"", 1_000_100)
				}
				nodes[index] = treeHandNode("block", nodeID(name), "tree", text)
				for _, named := range test.names[name] {
					target := contextTarget(named)
					names[index] = append(names[index], target)
					tuples[index] = append(tuples[index], treeHandTuple("in_document", refs.Target{Kind: "block", ID: nodeID(name)}, target))
					contexts[target] = treeHandNode(target.Kind, target.ID, "context", named)
				}
			}
			contextTuples := map[refs.Target][]model.IssueTreeTuple{}
			for _, link := range test.links {
				from, to := contextTarget(link[0]), contextTarget(link[1])
				contextTuples[from] = append(contextTuples[from], treeHandTuple("mentions", from, to))
			}
			walk := treeHandWalk("FULL-1", nodes, names, tuples, contexts, contextTuples)
			var cursor *string
			delivered := map[string]bool{}
			for index, expected := range test.answers {
				answer := treeHandPage(t, walk, cursor, test.cap)
				var next *string
				if expected.code != "" {
					var refusal struct {
						Code      string             `json:"code"`
						Node      model.IssueTreeEnd `json:"node"`
						NodeCount int                `json:"node_count"`
						Bound     int                `json:"bound"`
						Cursor    *string            `json:"cursor"`
					}
					if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
						t.Fatal(err)
					}
					if answer.Code != http.StatusRequestEntityTooLarge || refusal.Code != expected.code || refusal.Node != (model.IssueTreeEnd{Kind: "block", ID: nodeID(expected.nodes[0])}) {
						t.Fatalf("answer %d: want %s at %s, got %d %.300s", index, expected.code, expected.nodes[0], answer.Code, answer.Body)
					}
					if expected.code == "TREE_NODE_CONTEXT_TOO_LARGE" && (refusal.NodeCount != len(test.names[expected.nodes[0]])+1 || refusal.Bound != test.cap) {
						t.Errorf("node-bound refusal: count %d, bound %d", refusal.NodeCount, refusal.Bound)
					}
					if expected.code == "TREE_NODE_TOO_LARGE" && refusal.Bound != contracts.TreePageMaxBytes {
						t.Errorf("byte refusal must take precedence: bound %d", refusal.Bound)
					}
					next = refusal.Cursor
				} else {
					read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
					var got []string
					for _, node := range read.Nodes {
						if delivered[node.ID] {
							t.Errorf("node delivered twice: %s", node.ID)
						}
						delivered[node.ID] = true
						if node.Role == "context" {
							got = append(got, strings.TrimPrefix(node.ID, "FULL/"))
						} else {
							got = append(got, strings.TrimPrefix(node.ID, "FULL/spec#"))
						}
					}
					if !slices.Equal(got, expected.nodes) {
						t.Errorf("answer %d nodes: got %v, want %v", index, got, expected.nodes)
					}
					if len(read.Nodes) > test.cap || answer.Body.Len() > contracts.TreePageMaxBytes {
						t.Errorf("page exceeds a bound: %d nodes, %d bytes", len(read.Nodes), answer.Body.Len())
					}
					for _, tuple := range read.Tuples {
						if tuple.To.Kind == "artifact" && !delivered[tuple.To.ID] {
							t.Errorf("context must be on first tuple-reference page: %+v", tuple)
						}
					}
					want := 0
					for _, later := range test.answers[index+1:] {
						want += len(later.nodes)
					}
					if want == 0 {
						if read.Remaining != nil {
							t.Errorf("final remaining is %v, want null", read.Remaining)
						}
					} else if read.Remaining == nil || *read.Remaining != want {
						t.Errorf("answer %d exact full-continuation remaining: got %v, want %d", index, read.Remaining, want)
					}
					next = read.Cursor
				}
				if index == len(test.answers)-1 {
					if next != nil {
						t.Error("final cursor must be null")
					}
					break
				}
				nextID, owed := treeHandCursor(t, next)
				if want := nodeID(test.answers[index+1].nodes[0]); nextID != want {
					t.Errorf("next cursor names %s, want %s", nextID, want)
				}
				var gotOwed []string
				for _, target := range owed {
					gotOwed = append(gotOwed, strings.TrimPrefix(target[1], "FULL/"))
				}
				if !slices.Equal(gotOwed, expected.owed) {
					t.Errorf("answer %d owed: got %v, want %v", index, gotOwed, expected.owed)
				}
				cursor = next
			}
		})
	}
}

// treeFencedNode holds code in a typed document callout. Fenced content can approach the document
// byte bound without becoming an oversized ordinary paragraph or an anchored comment.
func treeFencedNode(id, code string) model.IssueTreeNode {
	_, block, _ := strings.Cut(id, "#")
	node := treeHandNode("block", id, "tree", ":::callout{#"+block+"}\n```text\n"+code+"\n```\n:::\n")
	node.BlockID, node.Supertag = block, "callout"
	return node
}

func treeSizedFencedNode(t *testing.T, id string, want int) model.IssueTreeNode {
	t.Helper()
	// '<' occupies one source byte and six response bytes. The remaining ASCII padding occupies
	// one byte on both sides. The whole document is still below its shared raw Markdown bound.
	code := unshownText("Fixture code.") + "\n" + strings.Repeat("<", 320_000)
	node := treeFencedNode(id, code)
	size, err := encodedLength(node)
	if err != nil || want < size {
		t.Fatalf("cannot size fenced node to %d bytes from %d: %v", want, size, err)
	}
	node = treeFencedNode(id, code+strings.Repeat("w", want-size))
	if len(node.Text) > pmdoc.MaxDocumentBytes {
		t.Fatal("fenced fixture exceeds the stored Markdown bound")
	}
	return node
}

// treePayloadBytes measures only array payloads through the response encoder, independently of
// the planner's cached node and tuple arithmetic.
func treePayloadBytes(t *testing.T, node, context model.IssueTreeNode, tuple model.IssueTreeTuple) int {
	t.Helper()
	page := model.IssueTreeRead{Nodes: []model.IssueTreeNode{node, context}, Tuples: []model.IssueTreeTuple{tuple}}
	whole, err := encodedLength(page)
	if err != nil {
		t.Fatal(err)
	}
	page.Nodes, page.Tuples = []model.IssueTreeNode{}, []model.IssueTreeTuple{}
	empty, err := encodedLength(page)
	if err != nil {
		t.Fatal(err)
	}
	return whole - empty
}

func testTreeContinuationCost(t *testing.T) {
	t.Run("near-envelope-refusal-band", func(t *testing.T) {
		// This is a preassembled visible walk, not a claim that the legacy writers create the
		// entire distinct-context arrangement. Every large text is valid document-shaped code.
		for _, count := range []int{6, 22} {
			if !t.Run(fmt.Sprintf("%d-contexts", count), func(t *testing.T) {
				nodes := []model.IssueTreeNode{treeHandNode("block", "COST/spec#head", "tree", "First.")}
				names := make([][]refs.Target, 1, 1+2*count)
				tuples := make([][]model.IssueTreeTuple, 1, 1+2*count)
				contexts := map[refs.Target]model.IssueTreeNode{}
				for index := range count {
					id := fmt.Sprintf("COST/spec#r%02d", index)
					target := refs.Target{Kind: "artifact", ID: fmt.Sprintf("COST/c%02d", index)}
					context := treeHandNode(target.Kind, target.ID, "context", fmt.Sprintf("c%02d.md", index))
					tuple := treeHandTuple("in_document", refs.Target{Kind: "block", ID: id}, target)
					empty := treeFencedNode(id, "")
					own, err := encodedLength(empty)
					if err != nil {
						t.Fatal(err)
					}
					node := treeSizedFencedNode(t, id, own+contracts.TreePageMaxBytes-1-treePayloadBytes(t, empty, context, tuple))
					if got := treePayloadBytes(t, node, context, tuple); got != contracts.TreePageMaxBytes-1 {
						t.Fatalf("near-envelope payload is %d bytes, want %d", got, contracts.TreePageMaxBytes-1)
					}
					nodes = append(nodes, node)
					names = append(names, []refs.Target{target})
					tuples = append(tuples, []model.IssueTreeTuple{tuple})
					contexts[target] = context
				}
				for index := range count {
					id := fmt.Sprintf("COST/spec#n%02d", index)
					target := refs.Target{Kind: "artifact", ID: fmt.Sprintf("COST/c%02d", index)}
					nodes = append(nodes, treeHandNode("block", id, "tree", "Later."))
					names = append(names, []refs.Target{target})
					tuples = append(tuples, []model.IssueTreeTuple{treeHandTuple("in_document", refs.Target{Kind: "block", ID: id}, target)})
				}
				walk := treeHandWalk("COST-1", nodes, names, tuples, contexts, map[refs.Target][]model.IssueTreeTuple{})
				states := 0
				observe := func(visited, pending int) {
					states = visited
					if visited > 4*len(nodes) || pending > 2*len(nodes) {
						t.Fatalf("continuation work must scale linearly for an envelope-refused band: %d states, %d pending, %d nodes", visited, pending, len(nodes))
					}
				}
				first := treeHandPage(t, walk, nil, 2, observe)
				read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: first.Code, Body: first.Body.Bytes()})
				if !slices.Equal(treeHandIDs(read), []string{"COST/spec#head"}) || read.Remaining == nil || *read.Remaining != 3*count {
					t.Fatalf("the band refuses %d nodes, then delivers %d nodes and contexts: %v remaining %v", count, count, treeHandIDs(read), read.Remaining)
				}
				if id, owed := treeHandCursor(t, read.Cursor); id != "COST/spec#r00" || len(owed) != 0 {
					t.Errorf("first cursor: %s owing %v", id, owed)
				}
				if states == 0 {
					t.Fatal("no work evidence for the context-bearing continuation")
				}
				// At six contexts, also walk every answer: each large node is refused and each
				// small node later delivers its own context, exactly once.
				if count == 6 {
					cursor := read.Cursor
					for index := range count {
						answer := treeHandPage(t, walk, cursor, 2, observe)
						var refusal issueTreeNodeTooLarge
						if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
							t.Fatal(err)
						}
						if answer.Code != 413 || refusal.Code != "TREE_NODE_TOO_LARGE" || refusal.Node.ID != fmt.Sprintf("COST/spec#r%02d", index) {
							t.Fatalf("near-envelope node must be refused: %d %.300s", answer.Code, answer.Body)
						}
						next, owed := treeHandCursor(t, refusal.Cursor)
						wantNext := fmt.Sprintf("COST/spec#r%02d", index+1)
						if index == count-1 {
							wantNext = "COST/spec#n00"
						}
						if next != wantNext || len(owed) != index+1 {
							t.Fatalf("refusal cursor: %s owing %v", next, owed)
						}
						cursor = refusal.Cursor
					}
					for index := range count {
						answer := treeHandPage(t, walk, cursor, 2, observe)
						page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
						want := []string{fmt.Sprintf("COST/spec#n%02d", index), fmt.Sprintf("COST/c%02d", index)}
						if !slices.Equal(treeHandIDs(page), want) {
							t.Fatalf("later context delivery: got %v, want %v", treeHandIDs(page), want)
						}
						left := 2 * (count - index - 1)
						if left == 0 {
							if page.Remaining != nil || page.Cursor != nil {
								t.Error("last page must have null remaining and cursor")
							}
						} else if page.Remaining == nil || *page.Remaining != left {
							t.Errorf("later remaining: got %v, want %d", page.Remaining, left)
						}
						cursor = page.Cursor
					}
				}
			}) {
				// The smaller case already failed; expanding a failing witness adds no proof.
				return
			}
		}
	})
	t.Run("remaining-digit-boundaries", testTreeRemainingDigitBoundaries)
	t.Run("ordinary-tail-work", testTreeOrdinaryTailWork)
	t.Run("batched-tail-display-reads", testTreeBatchedTailDisplayReads)
}

func testTreeRemainingDigitBoundaries(t *testing.T) {
	for _, lower := range []int{9, 99} {
		for _, delivered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d-next-context-delivered-%t", lower, delivered), func(t *testing.T) {
				own := refs.Target{Kind: "artifact", ID: "DIGIT/own"}
				future := refs.Target{Kind: "artifact", ID: "DIGIT/future"}
				nodeID := "DIGIT/spec#candidate"
				node := treeFencedNode(nodeID, "")
				context := treeHandNode(own.Kind, own.ID, "context", "own.md")
				tuple := treeHandTuple("in_document", refs.Target{Kind: "block", ID: nodeID}, own)
				reader := treeReaderDigest(model.Actor{Kind: "user", ID: "alice"})
				cursor := (treeCursor{Issue: "DIGIT-1", Source: strings.Repeat("0", 64), Reader: reader, Kind: "block", ID: "DIGIT/spec#f00"}).encode()
				expected := model.IssueTreeRead{
					Issue: "DIGIT-1", Documents: &model.IssueTreeDocuments{},
					Nodes: []model.IssueTreeNode{node, context}, DocumentNodes: []model.IssueTreeDocumentNode{},
					Tuples: []model.IssueTreeTuple{tuple}, Cursor: &cursor, Remaining: &lower,
				}
				var body bytes.Buffer
				if err := json.NewEncoder(&body).Encode(expected); err != nil {
					t.Fatal(err)
				}
				size, err := encodedLength(node)
				if err != nil {
					t.Fatal(err)
				}
				node = treeSizedFencedNode(t, nodeID, size+contracts.TreePageMaxBytes-body.Len())
				expected.Nodes[0] = node
				body.Reset()
				if err := json.NewEncoder(&body).Encode(expected); err != nil || body.Len() != contracts.TreePageMaxBytes {
					t.Fatalf("lower-digit envelope must fill the byte bound: %d: %v", body.Len(), err)
				}
				higher := lower + 1
				expected.Remaining = &higher
				body.Reset()
				if err := json.NewEncoder(&body).Encode(expected); err != nil || body.Len() != contracts.TreePageMaxBytes+1 {
					t.Fatalf("higher-digit envelope must exceed the bound by one byte: %d: %v", body.Len(), err)
				}
				nodes := []model.IssueTreeNode{treeFencedNode("DIGIT/spec#head", strings.Repeat("w", 32_000)), node}
				names := [][]refs.Target{nil, {own}}
				tuples := [][]model.IssueTreeTuple{nil, {tuple}}
				contexts := map[refs.Target]model.IssueTreeNode{
					own: context, future: treeHandNode(future.Kind, future.ID, "context", "future.md"),
				}
				for index := range lower {
					id := fmt.Sprintf("DIGIT/spec#f%02d", index)
					text := "Small."
					tailNode := treeHandNode("block", id, "tree", text)
					var named []refs.Target
					if !delivered && index == 0 {
						tailNode = treeFencedNode(id, strings.Repeat("<", 334_000))
						named = []refs.Target{future}
					}
					if delivered && index == lower-1 {
						named = []refs.Target{future}
					}
					var relations []model.IssueTreeTuple
					if len(named) != 0 {
						relations = []model.IssueTreeTuple{treeHandTuple("in_document", refs.Target{Kind: "block", ID: id}, future)}
					}
					nodes = append(nodes, tailNode)
					names = append(names, named)
					tuples = append(tuples, relations)
				}
				walk := treeHandWalk("DIGIT-1", nodes, names, tuples, contexts, map[refs.Target][]model.IssueTreeTuple{})
				first := treeHandPage(t, walk, nil, 3)
				read := apitest.TreeJSON(t, apitest.TreeAnswer{Status: first.Code, Body: first.Body.Bytes()})
				if !slices.Equal(treeHandIDs(read), []string{"DIGIT/spec#head"}) || read.Remaining == nil || *read.Remaining != lower+2 {
					t.Fatalf("first page must count the exact later delivery: %v remaining %v", treeHandIDs(read), read.Remaining)
				}
				answer := treeHandPage(t, walk, read.Cursor, 3)
				if delivered {
					var refused issueTreeNodeTooLarge
					if err := json.Unmarshal(answer.Body.Bytes(), &refused); err != nil || answer.Code != 413 || refused.Code != "TREE_NODE_TOO_LARGE" || refused.Node.ID != nodeID {
						t.Fatalf("the higher-digit accepted tail makes the candidate too large: %d %.300s: %v", answer.Code, answer.Body, err)
					}
					if next, owed := treeHandCursor(t, refused.Cursor); next != "DIGIT/spec#f00" || len(owed) != 0 {
						t.Errorf("refusal continuation: %s owing %v", next, owed)
					}
				} else {
					page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
					if answer.Body.Len() != contracts.TreePageMaxBytes || !slices.Equal(treeHandIDs(page), []string{nodeID, own.ID}) || page.Remaining == nil || *page.Remaining != lower {
						t.Errorf("the lower-digit accepted tail must fit exactly: %d bytes, %v remaining %v", answer.Body.Len(), treeHandIDs(page), page.Remaining)
					}
					if next, owed := treeHandCursor(t, page.Cursor); next != "DIGIT/spec#f00" || len(owed) != 0 {
						t.Errorf("accepted continuation: %s owing %v", next, owed)
					}
				}
			})
		}
	}
}

func testTreeOrdinaryTailWork(t *testing.T) {
	for _, count := range []int{512, 8192} {
		nodes := make([]model.IssueTreeNode, count)
		names := make([][]refs.Target, count)
		tuples := make([][]model.IssueTreeTuple, count)
		for index := range nodes {
			nodes[index] = treeHandNode("message", fmt.Sprintf("ordinary-%05d", index), "tree", "Small.")
		}
		walk := treeHandWalk("PLAIN-1", nodes, names, tuples, map[refs.Target]model.IssueTreeNode{}, map[refs.Target][]model.IssueTreeTuple{})
		observe := func(states, pending int) {
			if states > 8 || pending > 8 {
				t.Fatalf("an ordinary tail must not allocate a frame per node: %d nodes, %d states, %d pending", count, states, pending)
			}
		}
		answer := treeHandPage(t, walk, nil, 2, observe)
		page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
		if len(page.Nodes) != 2 || page.Remaining == nil || *page.Remaining != count-2 {
			t.Errorf("ordinary tail count: %v nodes, remaining %v, want %d", len(page.Nodes), page.Remaining, count-2)
		}
	}
	t.Run("already-delivered-context", func(t *testing.T) {
		const count = 8192
		target := refs.Target{Kind: "artifact", ID: "SHARED/notes"}
		nodes := make([]model.IssueTreeNode, count)
		names := make([][]refs.Target, count)
		tuples := make([][]model.IssueTreeTuple, count)
		for index := range nodes {
			id := fmt.Sprintf("shared-%05d", index)
			nodes[index] = treeHandNode("message", id, "tree", "Small.")
			names[index] = []refs.Target{target}
			tuples[index] = []model.IssueTreeTuple{treeHandTuple("mentions", refs.Target{Kind: "message", ID: id}, target)}
		}
		contexts := map[refs.Target]model.IssueTreeNode{target: treeHandNode(target.Kind, target.ID, "context", "notes.md")}
		walk := treeHandWalk("SHARED-1", nodes, names, tuples, contexts, map[refs.Target][]model.IssueTreeTuple{})
		observe := func(states, pending int) {
			if states > 8 || pending > 8 {
				t.Fatalf("an answered context must not create a frame per later reference: %d states, %d pending", states, pending)
			}
		}
		answer := treeHandPage(t, walk, nil, 2, observe)
		page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
		if !slices.Equal(treeHandIDs(page), []string{"shared-00000", target.ID}) || page.Remaining == nil || *page.Remaining != count-1 {
			t.Fatalf("shared context count: %v remaining %v", treeHandIDs(page), page.Remaining)
		}
	})
	t.Run("owed-across-an-ordinary-span", func(t *testing.T) {
		const count = 8192
		target := refs.Target{Kind: "artifact", ID: "SPAN/notes"}
		nodes := make([]model.IssueTreeNode, count)
		names := make([][]refs.Target, count)
		tuples := make([][]model.IssueTreeTuple, count)
		for index := range nodes {
			nodes[index] = treeHandNode("message", fmt.Sprintf("span-%05d", index), "tree", "Small.")
		}
		nodes[1] = treeFencedNode("SPAN/spec#refused", strings.Repeat("<", 334_000))
		for _, index := range []int{1, count - 1} {
			names[index] = []refs.Target{target}
			tuples[index] = []model.IssueTreeTuple{treeHandTuple("mentions", refs.Target{Kind: nodes[index].Kind, ID: nodes[index].ID}, target)}
		}
		contexts := map[refs.Target]model.IssueTreeNode{target: treeHandNode(target.Kind, target.ID, "context", "notes.md")}
		walk := treeHandWalk("SPAN-1", nodes, names, tuples, contexts, map[refs.Target][]model.IssueTreeTuple{})
		observe := func(states, pending int) {
			if states > 8 || pending > 8 {
				t.Fatalf("an owed context must skip the ordinary span: %d states, %d pending", states, pending)
			}
		}
		first := treeHandPage(t, walk, nil, 2, observe)
		page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: first.Code, Body: first.Body.Bytes()})
		if !slices.Equal(treeHandIDs(page), []string{"span-00000"}) || page.Remaining == nil || *page.Remaining != count {
			t.Fatalf("full span count: %v remaining %v", treeHandIDs(page), page.Remaining)
		}
		refusal := treeHandPage(t, walk, page.Cursor, 2, observe)
		var body issueTreeNodeTooLarge
		if err := json.Unmarshal(refusal.Body.Bytes(), &body); err != nil || refusal.Code != 413 {
			t.Fatalf("span refusal: %d %.300s: %v", refusal.Code, refusal.Body, err)
		}
		if next, owed := treeHandCursor(t, body.Cursor); next != "span-00002" || !reflect.DeepEqual(owed, [][2]string{{target.Kind, target.ID}}) {
			t.Fatalf("span continuation: %s owing %v", next, owed)
		}
		ordinary := treeHandPage(t, walk, body.Cursor, 2, observe)
		later := apitest.TreeJSON(t, apitest.TreeAnswer{Status: ordinary.Code, Body: ordinary.Body.Bytes()})
		if !slices.Equal(treeHandIDs(later), []string{"span-00002", "span-00003"}) || later.Remaining == nil || *later.Remaining != count-3 {
			t.Fatalf("ordinary span page: %v remaining %v", treeHandIDs(later), later.Remaining)
		}
		if _, owed := treeHandCursor(t, later.Cursor); !reflect.DeepEqual(owed, [][2]string{{target.Kind, target.ID}}) {
			t.Errorf("ordinary page must retain the owed context: %v", owed)
		}
	})
}

func testTreeBatchedTailDisplayReads(t *testing.T) {
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{store: traced, identity: headerIdentity(database), settle: time.Hour})
	const count = 130
	nodes := []model.IssueTreeNode{treeHandNode("message", "batch-head", "tree", unshownText("First body."))}
	names := make([][]refs.Target, 1, count+1)
	tuples := make([][]model.IssueTreeTuple, 1, count+1)
	contexts := map[refs.Target]model.IssueTreeNode{}
	for index := range count {
		id := fmt.Sprintf("batch-%03d", index)
		target := refs.Target{Kind: "artifact", ID: fmt.Sprintf("BATCH/doc-%03d", index)}
		nodes = append(nodes, treeHandNode("message", id, "tree", unshownText("A distinct future body.")))
		names = append(names, []refs.Target{target})
		tuples = append(tuples, []model.IssueTreeTuple{treeHandTuple("anchored_to", refs.Target{Kind: "message", ID: id}, target)})
		contexts[target] = treeHandNode(target.Kind, target.ID, "context", "notes.md")
	}
	walk := treeHandWalk("BATCH-1", nodes, names, tuples, contexts, map[refs.Target][]model.IssueTreeTuple{})
	request := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, "/api/v1/issues/BATCH-1/tree", nil)
	originalNodes := slices.Clone(nodes)
	request.Header.Set("Dispatch-Trees", "1")
	counter.take()
	answer := httptest.NewRecorder()
	served.writeIssueTreePage(answer, request, newTreePagePlanner(served, request.Context(), wantsDisplayTrees(request), walk, treeQuery{reader: treeReaderDigest(model.Actor{Kind: "user", ID: "alice"})}, 2))
	page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
	if len(page.Nodes) != 1 || len(page.Nodes[0].TextTree) == 0 || page.Remaining == nil || *page.Remaining != 2*count {
		t.Fatalf("short page with complete requested trees and exact tail count: %v remaining %v", treeHandIDs(page), page.Remaining)
	}
	reads := 0
	for _, statement := range counter.take() {
		if strings.Contains(statement, "from text_trees") {
			reads++
		}
	}
	// A cold request needs a bounded number of batches, not one round trip per future body.
	if reads == 0 || reads > 2+(count+63)/64 {
		t.Errorf("cold tail display reads must be batched: %d reads for %d future bodies", reads, count)
	}
	// A later page still returns every requested tree, including its context's.
	walk = treeHandWalk("BATCH-1", originalNodes, names, tuples, contexts, map[refs.Target][]model.IssueTreeTuple{})
	request = httptest.NewRequest(http.MethodGet, "/api/v1/issues/BATCH-1/tree", nil)
	request.Header.Set("Dispatch-Trees", "1")
	position, ok := parseTreeCursor(*page.Cursor)
	if !ok {
		t.Fatal("invalid batch continuation")
	}
	answer = httptest.NewRecorder()
	served.writeIssueTreePage(answer, request, newTreePagePlanner(served, request.Context(), wantsDisplayTrees(request), walk, treeQuery{reader: position.Reader, cursor: &position}, 2))
	next := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
	if !slices.Equal(treeHandIDs(next), []string{"batch-000", "BATCH/doc-000"}) {
		t.Fatalf("display continuation: %v", treeHandIDs(next))
	}
	for _, node := range next.Nodes {
		if len(node.TextTree) == 0 {
			t.Errorf("requested display tree missing for %s", node.ID)
		}
	}
	t.Run("provably-refused-text-is-not-prefetched", func(t *testing.T) {
		target := refs.Target{Kind: "artifact", ID: "PREFETCH/notes"}
		context := treeHandNode(target.Kind, target.ID, "context", "notes.md")
		id := "PREFETCH/spec#skip-future-tree"
		tuple := treeHandTuple("in_document", refs.Target{Kind: "block", ID: id}, target)
		empty := treeFencedNode(id, "")
		own, err := encodedLength(empty)
		if err != nil {
			t.Fatal(err)
		}
		large := treeSizedFencedNode(t, id, own+contracts.TreePageMaxBytes-1-treePayloadBytes(t, empty, context, tuple))
		sum := pmdoc.TextSum(large.Text)
		if _, held := pmdoc.HeldDisplayTree(sum, pmdoc.DisplayLatest); held {
			t.Fatal("future-text fixture was already displayed")
		}
		nodes := []model.IssueTreeNode{
			treeHandNode("message", "prefetch-head", "tree", unshownText("Only the head.")),
			large,
			treeHandNode("message", "prefetch-last", "tree", unshownText("The later context reference.")),
		}
		names := [][]refs.Target{nil, {target}, {target}}
		tuples := [][]model.IssueTreeTuple{nil, {tuple}, {treeHandTuple("mentions", refs.Target{Kind: "message", ID: "prefetch-last"}, target)}}
		walk := treeHandWalk("PREFETCH-1", nodes, names, tuples, map[refs.Target]model.IssueTreeNode{target: context}, map[refs.Target][]model.IssueTreeTuple{})
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/PREFETCH-1/tree", nil)
		request.Header.Set("Dispatch-Trees", "1")
		answer := httptest.NewRecorder()
		served.writeIssueTreePage(answer, request, newTreePagePlanner(served, request.Context(), wantsDisplayTrees(request), walk, treeQuery{reader: treeReaderDigest(model.Actor{Kind: "user", ID: "alice"})}, 2))
		page := apitest.TreeJSON(t, apitest.TreeAnswer{Status: answer.Code, Body: answer.Body.Bytes()})
		if !slices.Equal(treeHandIDs(page), []string{"prefetch-head"}) || page.Remaining == nil || *page.Remaining != 3 {
			t.Fatalf("prefetch page: %v remaining %v", treeHandIDs(page), page.Remaining)
		}
		if _, held := pmdoc.HeldDisplayTree(sum, pmdoc.DisplayLatest); held {
			t.Error("a future node proved too large without display trees must not be rendered")
		}
	})
}
