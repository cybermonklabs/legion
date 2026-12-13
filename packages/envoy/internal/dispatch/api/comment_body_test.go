package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// commentBodyAnswer is a 200 of GET /api/v2/comments/{id}/body, its ETag and the revision that
// tag names. It holds the answer to what the comment's body and its block index decide: the
// members id, body, indexed and blocks and no other, each block's id, from, to and text and no
// other - no embedding, graph node, ref or changed time - and each block's text the body's from
// to to, in UTF-16 code units; and the ETag to the answer's own strong tag,
// "<revision>-<digest>", the revision it was read at and the SHA-256 of what it answers
// (commentBodyV2.etag), so the tag covers every member of the body the answer holds.
func commentBodyAnswer(t *testing.T, step string, response *httptest.ResponseRecorder) (commentBodyV2, string, int) {
	t.Helper()
	return commentBodyAnswerFor(t, step, response, false)
}

// commentBodyWriteAnswer is a 200 of PUT /api/v2/comments/{id}/body, read as commentBodyAnswer
// reads a GET, with one more member: the write's recipients, which every write whose answer is an
// object carries (write_recipients). The ETag covers the body's members alone, as a GET's does.
func commentBodyWriteAnswer(t *testing.T, step string, response *httptest.ResponseRecorder) (commentBodyV2, string, int) {
	t.Helper()
	return commentBodyAnswerFor(t, step, response, true)
}

func commentBodyAnswerFor(t *testing.T, step string, response *httptest.ResponseRecorder, write bool) (commentBodyV2, string, int) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", step, response.Code, response.Body.String())
	}
	all := decodeBody[map[string]json.RawMessage](t, response)
	want := []string{"blocks", "body", "id", "indexed"}
	if write {
		want = append(want, "write_recipients")
	}
	if keys := slices.Sorted(maps.Keys(all)); !slices.Equal(keys, want) {
		t.Fatalf("%s: the answer holds the members %v, want %v: %s", step, keys, want, response.Body.String())
	}
	members := decodeBody[struct {
		Blocks []map[string]json.RawMessage `json:"blocks"`
	}](t, response)
	for index, block := range members.Blocks {
		if keys := slices.Sorted(maps.Keys(block)); !slices.Equal(keys, []string{"from", "id", "text", "to"}) {
			t.Fatalf("%s: block %d holds the members %v, want from, id, text and to: %s", step, index, keys, response.Body.String())
		}
	}
	answer := decodeBody[commentBodyV2](t, response)
	units := utf16.Encode([]rune(answer.Body))
	for _, block := range answer.Blocks {
		if block.From < 0 || block.From > block.To || block.To > len(units) || string(utf16.Decode(units[block.From:block.To])) != block.Text {
			t.Fatalf("%s: block %s at %d-%d holds %q, which is not the body's text there: %s", step, block.ID, block.From, block.To, block.Text, response.Body.String())
		}
	}
	etag := response.Header().Get("ETag")
	digits, _, cut := strings.Cut(strings.TrimPrefix(etag, `"`), "-")
	revision, err := strconv.Atoi(digits)
	answer.revision = revision
	if !cut || err != nil || revision < 0 || etag != answer.etag() {
		t.Fatalf("%s: ETag %q, want the answer's own strong tag, \"<revision>-<digest>\": %s", step, etag, answer.etag())
	}
	return answer, etag, revision
}

// describeBodyBlocks reads a comment body answer's blocks as one line: each block as
// <id>:<from>-<to>:<text>.
func describeBodyBlocks(blocks []commentBodyBlockV2) string {
	parts := make([]string, len(blocks))
	for index, block := range blocks {
		parts[index] = fmt.Sprintf("%s:%d-%d:%s", block.ID, block.From, block.To, block.Text)
	}
	return strings.Join(parts, " | ")
}

// commentBodyRead is GET /api/v2/comments/{id}/body as alice, and the ETag it carries.
func commentBodyRead(t *testing.T, handler http.Handler, id string) (commentBodyV2, string) {
	t.Helper()
	target := "/api/v2/comments/" + id + "/body"
	answer, etag, _ := commentBodyAnswer(t, "GET "+target, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"))
	return answer, etag
}

// commentBodyGet is GET /api/v2/comments/{id}/body as alice, naming ifNoneMatch in If-None-Match
// where it is not empty, and under gzip where gzip is true.
func commentBodyGet(t *testing.T, handler http.Handler, id, ifNoneMatch string, gzip bool) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, "/api/v2/comments/"+id+"/body", nil, "alice")
	if ifNoneMatch != "" {
		request.Header.Set("If-None-Match", ifNoneMatch)
	}
	if gzip {
		request.Header.Set("Accept-Encoding", "gzip")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// commentBodyPutRequest is PUT /api/v2/comments/{id}/body as login with input, one If-Match line
// for each of ifMatch, none where it is empty. A test that serves on a goroutine of its own builds
// it here, on the test's goroutine.
func commentBodyPutRequest(t *testing.T, id, login string, ifMatch []string, input map[string]any) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPut, "/api/v2/comments/"+id+"/body", input, login)
	for _, tag := range ifMatch {
		request.Header.Add("If-Match", tag)
	}
	return request
}

// putCommentBody serves commentBodyPutRequest as alice.
func putCommentBody(t *testing.T, handler http.Handler, id string, ifMatch []string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, commentBodyPutRequest(t, id, "alice", ifMatch, input))
	return response
}

// requireBodyRefusal fails unless response is code at its /api/v2 status, and answers its message.
func requireBodyRefusal(t *testing.T, step string, response *httptest.ResponseRecorder, code apicode.Code) string {
	t.Helper()
	got, text := refusalOf(t, response)
	if response.Code != code.Status() || got != code.Name() {
		t.Fatalf("%s: status=%d code=%s error=%q, want %d %s", step, response.Code, got, text, code.Status(), code.Name())
	}
	return text
}

// commentBodyState is what a PUT of a comment's body that writes nothing leaves as it found it,
// as one line: the body and edited_at the comment's read gives, its blocks and revision, the
// bodies its history keeps, and the comment.edited events of its issue's log.
func commentBodyState(t *testing.T, handler http.Handler, database *store.Store, issueKey, id string) string {
	t.Helper()
	stored := readThreadComment(t, handler, id)
	layout, revision := commentBlockLayout(t, database, id)
	var replaced int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from post_body_history where comment_id = $1`, id).Scan(&replaced); err != nil {
		t.Fatalf("count the bodies the history of comment %s keeps: %v", id, err)
	}
	edits := 0
	for _, event := range commentEventTypes(t, handler, issueKey) {
		if event == "comment.edited" {
			edits++
		}
	}
	return fmt.Sprintf("body %q edited at %q; blocks %s at revision %d; %d replaced bodies; %d comment.edited",
		stored.Body, deref(stored.EditedAt), layout, revision, replaced, edits)
}

// A save at the ETag its editor read is written, and the ids the editor carried stand where it
// sent them: a reworded block moved to the end keeps its id, where ids that followed the text
// would mint a new one for it, so a link to that block reads the block's new words. The read
// answers the body and its blocks at their offsets under a strong ETag of that answer at the
// comment's revision; the save answers the body it wrote under the ETag of the next revision's
// answer, as the read after it does.
func TestCommentBodyPutAtItsETagKeepsTheCarriedBlocksAndTheirLinks(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body saved at the ETag it read", "before")
	const first = "Alpha.\n\nBeta.\n\nGamma."
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": first}, "alice")

	read, etag, revision := commentBodyAnswer(t, "the read", commentBodyGet(t, handler, comment.ID, "", false))
	if read.ID != comment.ID || read.Body != first || revision != 1 || !read.Indexed || len(read.Blocks) != 3 {
		t.Fatalf("the read answers comment %s's body %q under ETag %s, indexed %v, blocks %s; want comment %s's %q at revision 1 with its three blocks",
			read.ID, read.Body, etag, read.Indexed, describeBodyBlocks(read.Blocks), comment.ID, first)
	}
	if beta := read.Blocks[1]; beta != (commentBodyBlockV2{ID: "b2", From: 8, To: 13, Text: "Beta."}) {
		t.Fatalf("the read's second block is %s, want b2 at 8-13 holding Beta.", describeBodyBlocks([]commentBodyBlockV2{beta}))
	}
	// The link to b2, as the comment's read with its blocks names it.
	withBlocks := decodeBody[struct {
		Blocks *model.ItemBlocks `json:"blocks"`
	}](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID+"?include=blocks", nil, "alice"))
	if withBlocks.Blocks == nil || len(withBlocks.Blocks.Blocks) != 3 || withBlocks.Blocks.Blocks[1].ID != "b2" || withBlocks.Blocks.Blocks[1].Ref == "" {
		t.Fatalf("the comment's read with its blocks names no ref of b2: %+v", withBlocks.Blocks)
	}
	betaRef := withBlocks.Blocks.Blocks[1].Ref

	const saved = "Alpha.\n\nGamma.\n\nBeta, said otherwise."
	response := putCommentBody(t, handler, comment.ID, []string{etag}, map[string]any{
		"body": saved, "blocks": carriedBlocks("b1", 0, "b3", 8, "b2", 16),
	})
	written, writtenETag, writtenRevision := commentBodyWriteAnswer(t, "PUT at "+etag, response)
	if written.ID != comment.ID || written.Body != saved || writtenRevision != 2 {
		t.Fatalf("the save answers comment %s's body %q under ETag %s, want comment %s's %q at revision 2", written.ID, written.Body, writtenETag, comment.ID, saved)
	}
	requireCommentBlocks(t, database, comment.ID, "the save at "+etag, "b1@1 b3@1 b2@2", 2)
	requireCommentBlockText(t, database, comment.ID, "b2", 2, new("Beta, said otherwise."))
	if got, want := describeBodyBlocks(written.Blocks), "b1:0-6:Alpha. | b3:8-14:Gamma. | b2:16-37:Beta, said otherwise."; got != want {
		t.Errorf("the save answers the blocks %s, want %s", got, want)
	}
	if again, againETag := commentBodyRead(t, handler, comment.ID); againETag != writtenETag ||
		describeBodyBlocks(again.Blocks) != describeBodyBlocks(written.Blocks) || again.Body != saved {
		t.Errorf("the read after the save answers %q under %s with %s, want what the save answered: %q under %s with %s",
			again.Body, againETag, describeBodyBlocks(again.Blocks), saved, writtenETag, describeBodyBlocks(written.Blocks))
	}

	targets := dispatchRequest(t, handler, http.MethodGet, "/api/v2/reference-targets?ref="+url.QueryEscape(betaRef), nil, "alice")
	if targets.Code != http.StatusOK {
		t.Fatalf("read the link to b2: status=%d body=%s", targets.Code, targets.Body.String())
	}
	link := decodeBody[page[displaymodel.ReferenceTarget]](t, targets)
	if len(link.Items) != 1 || link.Items[0].Gone || link.Items[0].Name != "Beta, said otherwise." {
		t.Fatalf("the link to b2 (%s) reads %+v after the save, want the block's new words, not gone", betaRef, link.Items)
	}
}

// The body's read is its own validator, under a strong tag of its answer, one for every content
// coding: two reads of one answer send the same bytes under the same tag, plain and under gzip,
// and a read whose If-None-Match names the tag, strong or weak (RFC 9110 13.1.2), is answered 304
// with no body under that tag. Once a save changes the body, a read naming the old tag is
// answered 200 with the new body under the new one.
func TestCommentBodyReadIsItsOwnValidator(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body read again", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")

	first := commentBodyGet(t, handler, comment.ID, "", false)
	_, etag, _ := commentBodyAnswer(t, "the first read", first)
	second := commentBodyGet(t, handler, comment.ID, "", false)
	if _, again, _ := commentBodyAnswer(t, "the second read", second); again != etag || second.Body.String() != first.Body.String() {
		t.Fatalf("two reads at one revision answer %s under %s and %s under %s, want the same bytes under one tag",
			first.Body.String(), etag, second.Body.String(), again)
	}
	if gzipped := commentBodyGet(t, handler, comment.ID, "", true); gzipped.Code != http.StatusOK || gzipped.Header().Get("ETag") != etag {
		t.Fatalf("the read under gzip answers %d under ETag %q, want 200 under %s, the tag of every coding", gzipped.Code, gzipped.Header().Get("ETag"), etag)
	}
	for _, named := range []string{etag, "W/" + etag, `"0", ` + etag} {
		for _, gzip := range []bool{false, true} {
			step := fmt.Sprintf("the read naming %s (gzip %v)", named, gzip)
			response := commentBodyGet(t, handler, comment.ID, named, gzip)
			if response.Code != http.StatusNotModified || response.Body.Len() != 0 || response.Header().Get("ETag") != etag {
				t.Fatalf("%s: status=%d ETag=%q with %d bytes of body, want 304 under %s with none", step, response.Code,
					response.Header().Get("ETag"), response.Body.Len(), etag)
			}
			if got := response.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
				t.Fatalf("%s: Cache-Control %q, want %q", step, got, taggedAnswerCacheControl)
			}
		}
	}

	const saved = "Alpha.\n\nBeta, saved."
	commentBodyWriteAnswer(t, "the save", putCommentBody(t, handler, comment.ID, []string{etag}, map[string]any{"body": saved}))
	again, moved, _ := commentBodyAnswer(t, "the read naming the tag from before the save", commentBodyGet(t, handler, comment.ID, etag, false))
	if moved == etag || again.Body != saved {
		t.Fatalf("the read naming %s after the save answers %q under %s, want the saved %q under a new tag", etag, again.Body, moved, saved)
	}
}

// An editor reads the body at one ETag, and another save - the author's other tab - changes the
// comment before the editor saves. The editor's save at the ETag it read is refused 409
// PRECONDITION_FAILED, naming the ETag the body holds now, with blocks carried or without, and so
// is one whose If-Match is the current ETag written weak, which names no body. None writes
// anything: the body, edited_at, blocks and revision, the history and the issue's log stand as
// the other save left them.
func TestCommentBodyPutAtAStaleETagIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body saved at a stale ETag", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	_, read := commentBodyRead(t, handler, comment.ID)

	_, current, _ := commentBodyWriteAnswer(t, "the other tab's save", putCommentBody(t, handler, comment.ID, []string{read}, map[string]any{
		"body": "Alpha.\n\nBeta, reworded.", "blocks": carriedBlocks("b1", 0, "b2", 8),
	}))
	if current == read {
		t.Fatalf("the other tab's save left the body at ETag %s, the one read, want it moved", read)
	}
	requireCommentBlocks(t, database, comment.ID, "the other tab's save", "b1@1 b2@2", 2)
	before := commentBodyState(t, handler, database, issue.Key, comment.ID)

	for _, stale := range []struct {
		name    string
		ifMatch string
		input   map[string]any
	}{
		{"the ETag read, with blocks", read, map[string]any{"body": "Beta.\n\nAlpha.", "blocks": carriedBlocks("b2", 0, "b1", 7)}},
		{"the ETag read, with no blocks", read, map[string]any{"body": "This tab's words."}},
		{"the current ETag written weak", "W/" + current, map[string]any{"body": "This tab's words."}},
	} {
		step := "PUT at " + stale.name
		text := requireBodyRefusal(t, step, putCommentBody(t, handler, comment.ID, []string{stale.ifMatch}, stale.input), apicode.PreconditionFailed)
		if !strings.Contains(text, current) {
			t.Fatalf("%s: the refusal says %q, want it to name %s, the ETag the body holds", step, text, current)
		}
		if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
			t.Fatalf("%s left the comment at\n\t%s\nwant it as the other save left it:\n\t%s", step, after, before)
		}
	}
	if _, etag := commentBodyRead(t, handler, comment.ID); etag != current {
		t.Fatalf("after the refused saves the read answers ETag %s, want %s", etag, current)
	}
}

// indexOwedComment indexes comment id, owed its block index (oweCommentIndex), as the block-index
// reconciliation indexes each item it finds owed (refs.IndexOwedItemBlocks).
func indexOwedComment(t *testing.T, database *store.Store, id string) {
	t.Helper()
	if indexed, err := refs.IndexOwedItemBlocks(context.Background(), database.Pool,
		refs.OwedItemBlock{Kind: refs.ItemComment, ID: id}, testOrigins); err != nil || !indexed {
		t.Fatalf("the reconciliation indexed comment %s = %v (%v), want it indexed", id, indexed, err)
	}
}

// The body's ETag covers its block index, which moves while the revision stands. rebuild-refs
// marks a comment owed its block index without moving its revision (refs.RebuildAll), and while
// the comment is owed the read answers indexed false with no blocks; the reconciliation's index of
// the body, which has not changed, keeps the revision and gives the blocks back
// (refs.IndexOwedItemBlocks). So the owed read and the indexed read of one body at one revision
// answer two tags. While the comment is owed, a read naming the owed tag is answered 304; once the
// index runs, it is answered 200 with the blocks under the indexed read's tag, never 304, which
// would leave the editor with no block ids to carry.
func TestCommentBodyETagMovesWithTheBlockIndexAtOneRevision(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body indexed again", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	const blocks = "b1:0-6:Alpha. | b2:8-13:Beta."

	indexed, indexedETag, revision := commentBodyAnswer(t, "the read while indexed", commentBodyGet(t, handler, comment.ID, "", false))
	if !indexed.Indexed || describeBodyBlocks(indexed.Blocks) != blocks {
		t.Fatalf("the read while indexed answers indexed %v, blocks %s; want indexed, %s", indexed.Indexed, describeBodyBlocks(indexed.Blocks), blocks)
	}

	oweCommentIndex(t, database, comment.ID)
	owed, owedETag, owedRevision := commentBodyAnswer(t, "the read while owed", commentBodyGet(t, handler, comment.ID, "", false))
	if owed.Body != indexed.Body || owedRevision != revision || owed.Indexed || len(owed.Blocks) != 0 {
		t.Fatalf("the read while owed answers %q at revision %d, indexed %v, blocks %s; want %q at revision %d, not indexed, with no blocks",
			owed.Body, owedRevision, owed.Indexed, describeBodyBlocks(owed.Blocks), indexed.Body, revision)
	}
	if owedETag == indexedETag {
		t.Fatalf("the read while owed answers ETag %s, the indexed read's, though it holds no block ids", owedETag)
	}
	// The control: while the comment is owed, the owed tag is the one the read gives, so the 200
	// below is the index's doing and not a tag that never matched.
	if response := commentBodyGet(t, handler, comment.ID, owedETag, false); response.Code != http.StatusNotModified {
		t.Fatalf("the read naming %s while the comment is owed: status=%d body=%s, want 304", owedETag, response.Code, response.Body.String())
	}

	indexOwedComment(t, database, comment.ID)
	requireCommentBlocks(t, database, comment.ID, "the index of the unchanged body", "b1@1 b2@1", revision)
	response := commentBodyGet(t, handler, comment.ID, owedETag, false)
	if response.Code != http.StatusOK {
		t.Fatalf("the read naming %s, the owed read's ETag, after the index: status=%d, want 200 with the blocks, never 304 over the owed answer",
			owedETag, response.Code)
	}
	again, againETag, againRevision := commentBodyAnswer(t, "the read naming the owed read's ETag after the index", response)
	if againRevision != revision || !again.Indexed || describeBodyBlocks(again.Blocks) != blocks {
		t.Fatalf("after the index the read answers revision %d, indexed %v, blocks %s; want revision %d, indexed, %s",
			againRevision, again.Indexed, describeBodyBlocks(again.Blocks), revision, blocks)
	}
	if againETag != indexedETag {
		t.Fatalf("after the index the read answers ETag %s, want %s, the tag of the same answer before the comment was owed", againETag, indexedETag)
	}
}

// An editor that opened a comment while it was owed its block index read no block ids, under that
// answer's ETag. The reconciliation then indexes the body, which has not changed, so the revision
// stands and the blocks come back (refs.IndexOwedItemBlocks). The editor's save at the ETag it
// read carries no ids, and its blocks would take ids by their text, so a link to a block it
// reworded could move: it is refused 409 PRECONDITION_FAILED, naming the ETag the body holds now,
// and writes nothing - the body, edited_at, blocks and revision, the history and the issue's log
// stand as the index left them.
func TestCommentBodyPutAtAnETagReadWhileOwedIsRefusedOnceTheIndexRuns(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body saved over a read made while owed", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	oweCommentIndex(t, database, comment.ID)
	owed, owedETag, _ := commentBodyAnswer(t, "the editor's read while owed", commentBodyGet(t, handler, comment.ID, "", false))
	if owed.Indexed || len(owed.Blocks) != 0 {
		t.Fatalf("the read while owed answers indexed %v, blocks %s; want not indexed, with no blocks", owed.Indexed, describeBodyBlocks(owed.Blocks))
	}

	indexOwedComment(t, database, comment.ID)
	requireCommentBlocks(t, database, comment.ID, "the index of the unchanged body", "b1@1 b2@1", 1)
	before := commentBodyState(t, handler, database, issue.Key, comment.ID)
	_, current := commentBodyRead(t, handler, comment.ID)
	if current == owedETag {
		t.Fatalf("the index left the body at ETag %s, the one read while owed, want it moved", current)
	}

	const step = "PUT at the ETag read while owed"
	text := requireBodyRefusal(t, step, putCommentBody(t, handler, comment.ID, []string{owedETag},
		map[string]any{"body": "Alpha.\n\nBeta, reworded."}), apicode.PreconditionFailed)
	if !strings.Contains(text, current) {
		t.Fatalf("%s: the refusal says %q, want it to name %s, the ETag the body holds", step, text, current)
	}
	if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
		t.Fatalf("%s left the comment at\n\t%s\nwant it as the index left it:\n\t%s", step, after, before)
	}
	if _, etag := commentBodyRead(t, handler, comment.ID); etag != current {
		t.Fatalf("after the refused save the read answers ETag %s, want %s", etag, current)
	}
}

// A save that names no ETag to hold it to - no If-Match, an empty one, or *, which any body
// matches - is refused 400 PRECONDITION_REQUIRED and writes nothing, so no client of this route
// writes over a body it did not read.
func TestCommentBodyPutWithNoETagIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body saved with no ETag", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The first words."}, "alice")
	before := commentBodyState(t, handler, database, issue.Key, comment.ID)
	for _, missing := range []struct {
		name    string
		ifMatch []string
	}{
		{"no If-Match", nil},
		{"an empty If-Match", []string{""}},
		{"If-Match: *", []string{"*"}},
		{"* beside an ETag", []string{`"1", *`}},
	} {
		step := "PUT with " + missing.name
		requireBodyRefusal(t, step, putCommentBody(t, handler, comment.ID, missing.ifMatch, map[string]any{"body": "Words read nowhere."}), apicode.PreconditionRequired)
		if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
			t.Fatalf("%s left the comment at\n\t%s\nwant it as it was:\n\t%s", step, after, before)
		}
	}
}

// Two saves made at one ETag - two tabs of the author saving at once - are not both written. The
// test holds the comment's owner lock until both saves wait on it, so whichever takes it first,
// neither has read the comment's body since the other's write. The save reads the body and its
// ETag after it takes that lock, so the one that takes it second reads the body the first one
// wrote and is refused 409 PRECONDITION_FAILED, and the comment reads the first one's body, with
// one replaced body in its history and one comment.edited.
func TestCommentBodyTwoPutsAtOneETagWriteOnlyOne(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Two saves at one ETag", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The first words."}, "alice")
	_, read := commentBodyRead(t, handler, comment.ID)

	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the comment's owner lock: %v", err)
	}
	bodies := []string{"The first tab's words.", "The second tab's words."}
	responses := make(chan *httptest.ResponseRecorder, len(bodies))
	for _, body := range bodies {
		request := commentBodyPutRequest(t, comment.ID, "alice", []string{read}, map[string]any{"body": body})
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			responses <- response
		}()
	}
	var early *httptest.ResponseRecorder
	testwait.Until(t, "both saves to wait on the comment's owner lock, or one to answer (the owner-lock waiters last read)", func() (int, bool) {
		select {
		case early = <-responses:
			return 0, true
		default:
		}
		waiting, _ := storetest.OwnerLockWaiters(t, database)
		return waiting, waiting >= len(bodies)
	})
	if early != nil {
		t.Fatalf("a save answered %d %s while this test held the comment's owner lock", early.Code, early.Body.String())
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}

	written := ""
	for range bodies {
		response := awaitResponse(t, responses)
		switch response.Code {
		case http.StatusOK:
			answer, _, _ := commentBodyWriteAnswer(t, "the save written", response)
			if written != "" {
				t.Fatalf("both saves at ETag %s were written: %q, then %q", read, written, answer.Body)
			}
			written = answer.Body
		default:
			requireBodyRefusal(t, "the save not written", response, apicode.PreconditionFailed)
		}
	}
	if written == "" {
		t.Fatalf("neither save at ETag %s was written", read)
	}
	layout, revision := commentBlockLayout(t, database, comment.ID)
	want := fmt.Sprintf("body %q edited at %q; blocks %s at revision %d; 1 replaced bodies; 1 comment.edited",
		written, deref(readThreadComment(t, handler, comment.ID).EditedAt), layout, revision)
	if got := commentBodyState(t, handler, database, issue.Key, comment.ID); got != want || revision != 2 {
		t.Fatalf("after the two saves the comment is at\n\t%s\nwant the one save written, at revision 2:\n\t%s", got, want)
	}
}

// Each read an editor takes the body and its revision from answers both from one snapshot: GET
// /api/v2/comments/{id}/body, and GET /api/v2/comments/{id}?include=blocks. The test holds a save
// open across the read: a transaction that takes the comment's owner lock, as every writer of a
// comment does, locks comment_block_state, and writes what an edit writes of the body - the row at
// the new body, edited now, and the block index of that body (refs.IndexItem), which moves the
// revision. The read is sent while the save is open and waits on the lock at its blocks statement,
// and the save commits while it waits (lockwaittest), so no clock decides where the save falls.
// Read on two snapshots, the answer paired the body from before the save with the revision the
// save wrote, and a save at that revision was taken over the saved body its editor never read.
// Read on one, the answer is the comment as a read before the save answers it, and the editor's
// save at the ETag GET /api/v2/comments/{id}/body answered for that comment is refused 409
// PRECONDITION_FAILED, the saved body standing.
func TestCommentBodyReadPairsTheBodyWithItsOwnRevisionWhileASaveCommits(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A read beside a save", "before")
	for _, row := range []struct {
		name   string
		target func(id string) string
		// describe is one answer of the read as one line, with the revision it gives.
		describe func(t *testing.T, step string, response *httptest.ResponseRecorder) (string, int)
	}{
		{
			name:   "GET /api/v2/comments/{id}/body",
			target: func(id string) string { return "/api/v2/comments/" + id + "/body" },
			describe: func(t *testing.T, step string, response *httptest.ResponseRecorder) (string, int) {
				t.Helper()
				answer, etag, revision := commentBodyAnswer(t, step, response)
				return fmt.Sprintf("comment %s's body %q; ETag %s, indexed %v; blocks %s",
					answer.ID, answer.Body, etag, answer.Indexed, describeBodyBlocks(answer.Blocks)), revision
			},
		},
		{
			name:   "GET /api/v2/comments/{id}?include=blocks",
			target: func(id string) string { return "/api/v2/comments/" + id + "?include=blocks" },
			describe: func(t *testing.T, step string, response *httptest.ResponseRecorder) (string, int) {
				t.Helper()
				if response.Code != http.StatusOK {
					t.Fatalf("%s: status=%d body=%s", step, response.Code, response.Body.String())
				}
				read := decodeBody[struct {
					Body     string            `json:"body"`
					EditedAt *string           `json:"edited_at"`
					Blocks   *model.ItemBlocks `json:"blocks"`
				}](t, response)
				if read.Blocks == nil || read.Blocks.Revision == nil {
					t.Fatalf("%s: no blocks or no revision: %s", step, response.Body.String())
				}
				return fmt.Sprintf("body %q edited at %q; revision %d, indexed %v, item edited at %v; blocks %s",
					read.Body, deref(read.EditedAt), *read.Blocks.Revision, read.Blocks.Indexed, read.Blocks.Item.EditedAt,
					describeItemBlocks(read.Blocks.Blocks)), *read.Blocks.Revision
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			const saved = "The saved words."
			comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The first words.\n\nThe second words."}, "alice")
			path := row.target(comment.ID)
			before, _ := row.describe(t, "the read before the save", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
			// The ETag of the comment as that read found it, which an editor that read it holds.
			_, held := commentBodyRead(t, handler, comment.ID)

			ctx := context.Background()
			save, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the save: %v", err)
			}
			defer func() { _ = save.Rollback(ctx) }()
			if err := store.LockOwner(ctx, save, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("take the comment's owner lock: %v", err)
			}
			if _, err := save.Exec(ctx, `lock table comment_block_state in access exclusive mode`); err != nil {
				t.Fatalf("lock comment_block_state: %v", err)
			}
			var editedAt time.Time
			if err := save.QueryRow(ctx, `update comments set body = $2, edited_at = now() where id = $1 returning edited_at`,
				comment.ID, saved).Scan(&editedAt); err != nil {
				t.Fatalf("write the saved body: %v", err)
			}
			// What the index states is handed over at the sentinel, in the save's transaction, as
			// a pass no event records hands it over (refs.IndexItem, graphstore.NoEvent).
			_, indexed, err := refs.IndexItem(ctx, save, refs.ItemComment, comment.ID, saved, testOrigins, editedAt, nil, nil)
			if err != nil {
				t.Fatalf("index the saved body: %v", err)
			}
			if err := graphstore.Caused(ctx, save, indexed, graphstore.NoEvent); err != nil {
				t.Fatalf("state the saved body's index: %v", err)
			}

			answered := startRead(t, handler, path)
			var early *httptest.ResponseRecorder
			testwait.Until(t, "the read's blocks statement to wait on comment_block_state, or the read to answer (the count waiting)", func() (int, bool) {
				select {
				case early = <-answered:
					return 0, true
				default:
				}
				var waiting int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from pg_stat_activity
					where datname = current_database() and `+lockwaittest.Waiting+` and query = $1
				`, itemBlockRowsQueries[refs.ItemComment]).Scan(&waiting); err != nil {
					t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
				}
				return waiting, waiting > 0
			})
			if early != nil {
				t.Fatalf("the read answered %d %s while the save held comment_block_state", early.Code, early.Body.String())
			}
			if err := save.Commit(ctx); err != nil {
				t.Fatalf("commit the save: %v", err)
			}
			raced, racedRevision := row.describe(t, "the read the save committed under", awaitAnswer(t, answered, "the read the save committed under"))
			if raced != before {
				t.Errorf("the read the save committed under answers\n\t%s\nwant the comment as the read before the save answered it, from one snapshot:\n\t%s", raced, before)
			}

			_, current := commentBodyRead(t, handler, comment.ID)
			if current == held {
				t.Fatalf("the save left the comment at ETag %s, the one read before it, want it moved", current)
			}
			step := fmt.Sprintf("the editor's save at ETag %s, the body's at revision %d, the one the read answered", held, racedRevision)
			text := requireBodyRefusal(t, step, putCommentBody(t, handler, comment.ID, []string{held},
				map[string]any{"body": "This tab's words."}), apicode.PreconditionFailed)
			if !strings.Contains(text, current) {
				t.Fatalf("%s: the refusal says %q, want it to name %s", step, text, current)
			}
			if stored := readThreadComment(t, handler, comment.ID); stored.Body != saved {
				t.Fatalf("after the editor's save the comment reads %q, want the saved %q", stored.Body, saved)
			}
		})
	}
}

// PATCH /api/v1/comments/{id} and PATCH /api/v2/comments/{id} keep the answer the clients already
// deployed rely on: no ETag guards them. At the comment's current base_revision the carried ids
// stand; at a base_revision another save moved past, the edit is still written, its carried list
// unchecked - it names an id the comment never had - and the ids follow the text; an edit with no
// base_revision is written; blocks without base_revision are 400 INVALID_COMMENT. Each written
// edit answers the comment, with no ETag.
func TestCommentBodyLeavesBothPATCHRoutesAsTheyWere(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "The edit routes as they were", "before")
	for _, path := range []string{"/api/v1/comments/", "/api/v2/comments/"} {
		comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
		patch := func(step string, input map[string]any, layout string, revision int) {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodPatch, path+comment.ID, input, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH %s, %s: status=%d body=%s", path, step, response.Code, response.Body.String())
			}
			if answered := decodeBody[model.Comment](t, response); answered.ID != comment.ID || answered.Body != input["body"] {
				t.Fatalf("PATCH %s, %s: answered comment %s with body %q, want comment %s with %q", path, step, answered.ID, answered.Body, comment.ID, input["body"])
			}
			if etag := response.Header().Get("ETag"); etag != "" {
				t.Fatalf("PATCH %s, %s: answered under ETag %s, want none", path, step, etag)
			}
			if stored := readThreadComment(t, handler, comment.ID); stored.Body != input["body"] {
				t.Fatalf("PATCH %s, %s: the comment reads %q, want %q", path, step, stored.Body, input["body"])
			}
			if layout != "" {
				requireCommentBlocks(t, database, comment.ID, "PATCH "+path+", "+step, layout, revision)
			}
		}
		patch("at the current base_revision with carried ids", map[string]any{
			"body": "Beta.\n\nAlpha.", "base_revision": 1, "blocks": carriedBlocks("b2", 0, "b1", 7),
		}, "b2@1 b1@1", 2)
		patch("at a base_revision another save moved past, carrying an id the comment never had", map[string]any{
			"body": "Alpha.\n\nBeta.", "base_revision": 1, "blocks": carriedBlocks("b9", 0, "b2", 8),
		}, "b1@1 b2@1", 3)
		patch("with no base_revision", map[string]any{"body": "Alpha.\n\nBeta, with no revision."}, "", 0)

		refused := dispatchRequest(t, handler, http.MethodPatch, path+comment.ID, map[string]any{
			"body": "Alpha.", "blocks": carriedBlocks("b1", 0),
		}, "alice")
		if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.InvalidComment.Name() || !strings.Contains(text, "base_revision") {
			t.Fatalf("PATCH %s with blocks and no base_revision: status=%d code=%s error=%q, want 400 %s naming base_revision",
				path, refused.Code, code, text, apicode.InvalidComment.Name())
		}
	}
}

// A PUT of the body the comment stores, with no blocks or with its current blocks where they
// start, is the no-op of a /api/v2 PUT: it answers the body under the ETag it holds and writes
// nothing - no edited_at, no history, no comment.edited, no revision.
func TestCommentBodyPutOfTheStoredBodyWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body saved unchanged", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	read, etag := commentBodyRead(t, handler, comment.ID)
	before := commentBodyState(t, handler, database, issue.Key, comment.ID)
	for _, unchanged := range []struct {
		name  string
		input map[string]any
	}{
		{"with no blocks", map[string]any{"body": read.Body}},
		{"with its current blocks", map[string]any{"body": read.Body, "blocks": carriedBlocks("b1", 0, "b2", 8)}},
	} {
		step := "PUT of the stored body " + unchanged.name
		answer, answerETag, _ := commentBodyWriteAnswer(t, step, putCommentBody(t, handler, comment.ID, []string{etag}, unchanged.input))
		if answerETag != etag || answer.Body != read.Body || describeBodyBlocks(answer.Blocks) != describeBodyBlocks(read.Blocks) {
			t.Fatalf("%s answers %q under %s with %s, want the read's %q under %s with %s", step, answer.Body, answerETag,
				describeBodyBlocks(answer.Blocks), read.Body, etag, describeBodyBlocks(read.Blocks))
		}
		if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
			t.Fatalf("%s left the comment at\n\t%s\nwant it as it was:\n\t%s", step, after, before)
		}
	}
}

// The body's write keeps the edit's rules: a caller who is not the author is 403 NOT_AUTHOR and a
// deleted comment is 409 POST_DELETED, each at the ETag the body holds and writing nothing, and
// the read of a deleted comment's body gives no part of the deleted text.
func TestCommentBodyPutKeepsTheEditsAuthorAndDeleteRules(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body saved by whom", "before")
	const words = "Alice's own words."
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": words}, "alice")
	_, etag := commentBodyRead(t, handler, comment.ID)
	before := commentBodyState(t, handler, database, issue.Key, comment.ID)

	bob := httptest.NewRecorder()
	handler.ServeHTTP(bob, commentBodyPutRequest(t, comment.ID, "bob", []string{etag}, map[string]any{"body": "Bob's words."}))
	requireBodyRefusal(t, "bob's PUT at "+etag, bob, apicode.NotAuthor)
	if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
		t.Fatalf("bob's PUT left the comment at\n\t%s\nwant it as it was:\n\t%s", after, before)
	}

	if deleted := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/comments/"+comment.ID, nil, "alice"); deleted.Code != http.StatusOK {
		t.Fatalf("delete the comment: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	read, deletedETag := commentBodyRead(t, handler, comment.ID)
	if read.ID != comment.ID || read.Body != "" || strings.Contains(describeBodyBlocks(read.Blocks), words) {
		t.Fatalf("the read of the deleted comment %s's body answers comment %s's %q with blocks %s, want no part of %q",
			comment.ID, read.ID, read.Body, describeBodyBlocks(read.Blocks), words)
	}
	if deletedETag == etag {
		t.Fatalf("the delete left the body at ETag %s, the one it had before, want the delete's index to move the revision", etag)
	}
	requireBodyRefusal(t, "alice's PUT of the deleted comment at "+deletedETag,
		putCommentBody(t, handler, comment.ID, []string{deletedETag}, map[string]any{"body": "Words after the delete."}), apicode.PostDeleted)
	if stored := readThreadComment(t, handler, comment.ID); stored.Body != "" || stored.DeletedAt == nil {
		t.Fatalf("after the refused PUT the deleted comment reads %q, deleted at %v, want it deleted with no body", stored.Body, stored.DeletedAt)
	}
}

func TestCommentBodyPutAtItsETagPersistsLinksMentionsAndParticipation(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body save's graph facts", "before")
	oldTarget := createInteractionIssue(t, handler, "OLD", "The link before the save", "before")
	newTarget := createInteractionIssue(t, handler, "NEW", "The link after the save", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "See dispatch://" + oldTarget.Key + ".",
	}, "alice")
	blockID := "comment/" + comment.ID + "#b1"
	created := writeEventOf(t, database, "comment.created", comment.ID)
	for _, from := range []struct{ kind, id string }{
		{graphstore.KindComment, comment.ID},
		{refs.BlockNodeKind, blockID},
	} {
		requireNewestRelation(t, database, "before the PUT", true, created,
			from.kind, from.id, graphstore.TupleMentions, graphstore.KindIssue, oldTarget.Key)
	}
	requireNewestRelation(t, database, "before the PUT names the person", false, graphstore.NoEvent,
		graphstore.KindComment, comment.ID, graphstore.TupleMentions, graphstore.KindPerson, mentionedPerson)
	requireNewestRelation(t, database, "before the person takes part", false, graphstore.NoEvent,
		graphstore.KindPerson, mentionedPerson, graphstore.TupleParticipatesIn, graphstore.KindComment, comment.ID)
	_, etag := commentBodyRead(t, handler, comment.ID)
	var firstEdit int64
	for _, save := range []struct {
		name, body string
		mentions   bool
	}{
		{"replace the link and newly mention a person",
			"See dispatch://" + newTarget.Key + " with dispatch://person/" + mentionedPerson + " for the review.", true},
		{"remove the link and the person's mention", "The review is complete.", false},
	} {
		written, writtenETag, _ := commentBodyWriteAnswer(t, save.name,
			putCommentBody(t, handler, comment.ID, []string{etag}, map[string]any{
				"body": save.body, "blocks": carriedBlocks("b1", 0),
			}))
		if written.Body != save.body || writtenETag == etag || len(written.Blocks) != 1 || written.Blocks[0].ID != "b1" {
			t.Fatalf("%s: PUT answers %q under %s with blocks %s, want %q under a new ETag with b1",
				save.name, written.Body, writtenETag, describeBodyBlocks(written.Blocks), save.body)
		}
		persisted, persistedETag := commentBodyRead(t, handler, comment.ID)
		if persisted.Body != save.body || persistedETag != writtenETag {
			t.Fatalf("%s: GET answers %q under %s, want the saved %q under %s",
				save.name, persisted.Body, persistedETag, save.body, writtenETag)
		}
		etag = writtenETag
		edited := writeEventOf(t, database, "comment.edited", comment.ID)
		if firstEdit == 0 {
			firstEdit = edited
		}
		for _, from := range []struct{ kind, id string }{
			{graphstore.KindComment, comment.ID},
			{refs.BlockNodeKind, blockID},
		} {
			requireNewestRelation(t, database, save.name+": the old link stays retracted", false, firstEdit,
				from.kind, from.id, graphstore.TupleMentions, graphstore.KindIssue, oldTarget.Key)
			requireNewestRelation(t, database, save.name+": the new link follows the body", save.mentions, edited,
				from.kind, from.id, graphstore.TupleMentions, graphstore.KindIssue, newTarget.Key)
		}
		requireNewestRelation(t, database, save.name+": the person's mention follows the body", save.mentions, edited,
			graphstore.KindComment, comment.ID, graphstore.TupleMentions, graphstore.KindPerson, mentionedPerson)
		requireNewestRelation(t, database, save.name+": the person's participation survives the mention", true, firstEdit,
			graphstore.KindPerson, mentionedPerson, graphstore.TupleParticipatesIn, graphstore.KindComment, comment.ID)

		for _, target := range []struct {
			key  string
			want bool
		}{{oldTarget.Key, false}, {newTarget.Key, save.mentions}} {
			backlinks := graphEdges(t, handler, url.Values{"to": {"dispatch://" + target.key}})
			found := slices.ContainsFunc(backlinks.Edges, func(edge model.GraphEdge) bool {
				return edge.Kind == graphstore.TupleMentions && edge.Node.Kind == refs.BlockNodeKind && edge.Node.ID == blockID
			})
			if found != target.want {
				t.Errorf("%s: References into %s lists comment block %s: %t, want %t; edges %+v",
					save.name, target.key, blockID, found, target.want, backlinks.Edges)
			}
		}
		answer := awaitHorizonRead(t, database, save.name+": the mentioned person's inbox", func() meInboxResponse {
			return readMeInboxAs(t, handler, mentionedPerson, nil)
		}, func(answer meInboxResponse) bool {
			return answer.Horizon >= edited
		}, func(answer meInboxResponse) string {
			return fmt.Sprintf("horizon %d, want at least edit %d; entries %v", answer.Horizon, edited, meInboxNodes(answer))
		})
		entry, found := meInboxEntryOfNode(answer, graphstore.KindComment, comment.ID)
		kinds := meInboxKinds(entry)
		if !found || !slices.Contains(kinds, graphstore.TupleParticipatesIn+"/"+meInboxOutbound) ||
			slices.Contains(kinds, graphstore.TupleMentions+"/"+meInboxInbound) != save.mentions ||
			slices.Contains(kinds, graphstore.TupleDeliveredTo+"/"+meInboxInbound) {
			t.Errorf("%s: the person's inbox holds comment %s: %t, relations %v; want participation, mentions %t and no delivery",
				save.name, comment.ID, found, kinds, save.mentions)
		}
	}
}
