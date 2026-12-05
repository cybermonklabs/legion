package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// commentBodyAnswer is a 200 of GET or PUT /api/v2/comments/{id}/body and its ETag, which it holds
// to the strong tag of the revision the answer's blocks name, the one tag the body's write takes.
func commentBodyAnswer(t *testing.T, step string, response *httptest.ResponseRecorder) (commentBodyV2, string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", step, response.Code, response.Body.String())
	}
	answer := decodeBody[commentBodyV2](t, response)
	etag := response.Header().Get("ETag")
	if answer.Blocks.Revision == nil || etag != fmt.Sprintf(`"%d"`, *answer.Blocks.Revision) {
		t.Fatalf("%s: ETag %q beside blocks.revision %s, want that revision as a strong tag", step, etag, describeRevision(answer.Blocks.Revision))
	}
	return answer, etag
}

// commentBodyRead is GET /api/v2/comments/{id}/body as alice, and the ETag it carries.
func commentBodyRead(t *testing.T, handler http.Handler, id string) (commentBodyV2, string) {
	t.Helper()
	target := "/api/v2/comments/" + id + "/body"
	return commentBodyAnswer(t, "GET "+target, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"))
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
// answers the body, its blocks at their offsets and the revision as a strong ETag; the save answers
// the body it wrote under the next revision's, as the read after it does.
func TestCommentBodyPutAtItsETagKeepsTheCarriedBlocksAndTheirLinks(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A body saved at the ETag it read", "before")
	const first = "Alpha.\n\nBeta.\n\nGamma."
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": first}, "alice")

	read, etag := commentBodyRead(t, handler, comment.ID)
	if read.Body != first || etag != `"1"` || !read.Blocks.Indexed || len(read.Blocks.Blocks) != 3 {
		t.Fatalf("the read answers body %q under ETag %s, indexed %v, blocks %s; want %q under \"1\" with its three blocks",
			read.Body, etag, read.Blocks.Indexed, describeItemBlocks(read.Blocks.Blocks), first)
	}
	beta := read.Blocks.Blocks[1]
	if beta.ID != "b2" || beta.From != 8 || beta.To != 13 || beta.Text != "Beta." || beta.Ref == "" {
		t.Fatalf("the read's second block is %s, want b2 at 8-13 holding Beta. with its ref", describeItemBlocks([]model.ItemBlock{beta}))
	}

	const saved = "Alpha.\n\nGamma.\n\nBeta, said otherwise."
	response := putCommentBody(t, handler, comment.ID, []string{etag}, map[string]any{
		"body": saved, "blocks": carriedBlocks("b1", 0, "b3", 8, "b2", 16),
	})
	written, writtenETag := commentBodyAnswer(t, "PUT at "+etag, response)
	if written.Body != saved || writtenETag != `"2"` {
		t.Fatalf("the save answers body %q under ETag %s, want %q under \"2\"", written.Body, writtenETag, saved)
	}
	requireCommentBlocks(t, database, comment.ID, "the save at "+etag, "b1@1 b3@1 b2@2", 2)
	requireCommentBlockText(t, database, comment.ID, "b2", 2, new("Beta, said otherwise."))
	ids := make([]string, len(written.Blocks.Blocks))
	for index, block := range written.Blocks.Blocks {
		ids[index] = block.ID
	}
	if got := strings.Join(ids, " "); got != "b1 b3 b2" || written.Blocks.Blocks[2].Text != "Beta, said otherwise." || written.Blocks.Blocks[2].From != 16 {
		t.Errorf("the save answers the blocks %s, want b1, b3, then b2 holding its new words from 16", describeItemBlocks(written.Blocks.Blocks))
	}
	if again, againETag := commentBodyRead(t, handler, comment.ID); againETag != writtenETag ||
		describeItemBlocks(again.Blocks.Blocks) != describeItemBlocks(written.Blocks.Blocks) || again.Body != saved {
		t.Errorf("the read after the save answers %q under %s with %s, want what the save answered: %q under %s with %s",
			again.Body, againETag, describeItemBlocks(again.Blocks.Blocks), saved, writtenETag, describeItemBlocks(written.Blocks.Blocks))
	}

	targets := dispatchRequest(t, handler, http.MethodGet, "/api/v2/reference-targets?ref="+url.QueryEscape(beta.Ref), nil, "alice")
	if targets.Code != http.StatusOK {
		t.Fatalf("read the link to b2: status=%d body=%s", targets.Code, targets.Body.String())
	}
	link := decodeBody[page[model.ReferenceTarget]](t, targets)
	if len(link.Items) != 1 || link.Items[0].Gone || link.Items[0].Name != "Beta, said otherwise." {
		t.Fatalf("the link to b2 (%s) reads %+v after the save, want the block's new words, not gone", beta.Ref, link.Items)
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

	_, current := commentBodyAnswer(t, "the other tab's save", putCommentBody(t, handler, comment.ID, []string{read}, map[string]any{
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
// neither has read the comment's revision since the other's write. The save reads the revision
// after it takes that lock, so the one that takes it second reads the revision the first one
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
			answer, _ := commentBodyAnswer(t, "the save written", response)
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
// save at the revision it gives is refused 409 PRECONDITION_FAILED, the saved body standing.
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
				answer, etag := commentBodyAnswer(t, step, response)
				return fmt.Sprintf("body %q; ETag %s, indexed %v, item edited at %v; blocks %s",
					answer.Body, etag, answer.Blocks.Indexed, answer.Blocks.Item.EditedAt, describeItemBlocks(answer.Blocks.Blocks)), *answer.Blocks.Revision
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
			before, read := row.describe(t, "the read before the save", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))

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
			if _, err := refs.IndexItem(ctx, save, refs.ItemComment, comment.ID, saved, testOrigins, editedAt, nil, nil); err != nil {
				t.Fatalf("index the saved body: %v", err)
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
			if current == commentBodyETag(read) {
				t.Fatalf("the save left the comment at ETag %s, the one read before it, want it moved", current)
			}
			step := fmt.Sprintf("the editor's save at revision %d, the one the read answered", racedRevision)
			text := requireBodyRefusal(t, step, putCommentBody(t, handler, comment.ID, []string{commentBodyETag(racedRevision)},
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
		answer, answerETag := commentBodyAnswer(t, step, putCommentBody(t, handler, comment.ID, []string{etag}, unchanged.input))
		if answerETag != etag || answer.Body != read.Body || describeItemBlocks(answer.Blocks.Blocks) != describeItemBlocks(read.Blocks.Blocks) {
			t.Fatalf("%s answers %q under %s with %s, want the read's %q under %s with %s", step, answer.Body, answerETag,
				describeItemBlocks(answer.Blocks.Blocks), read.Body, etag, describeItemBlocks(read.Blocks.Blocks))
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
	if read.Body != "" || strings.Contains(fmt.Sprint(read.Blocks), words) {
		t.Fatalf("the read of the deleted comment's body answers %q with blocks %s, want no part of %q", read.Body, describeItemBlocks(read.Blocks.Blocks), words)
	}
	requireBodyRefusal(t, "alice's PUT of the deleted comment at "+deletedETag,
		putCommentBody(t, handler, comment.ID, []string{deletedETag}, map[string]any{"body": "Words after the delete."}), apicode.PostDeleted)
	if stored := readThreadComment(t, handler, comment.ID); stored.Body != "" || stored.DeletedAt == nil {
		t.Fatalf("after the refused PUT the deleted comment reads %q, deleted at %v, want it deleted with no body", stored.Body, stored.DeletedAt)
	}
}
