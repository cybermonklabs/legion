package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deleteThreadComment(t *testing.T, handler http.Handler, id, login string) model.Comment {
	t.Helper()
	var response = dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+id, nil, login)
	if login == "" {
		response = sessionRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+id, map[string]any{
			"actor": sessionActor(),
		})
	}
	if response.Code != http.StatusOK {
		t.Fatalf("delete comment %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return decodeBody[model.Comment](t, response)
}

type commentBlockRow struct {
	current bool
	excerpt string
}

func commentBlockRows(t *testing.T, database *store.Store, commentID string) []commentBlockRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select position is not null, excerpt from comment_blocks
		where comment_id = $1 order by block_id
	`, commentID)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", commentID, err)
	}
	defer rows.Close()
	var blocks []commentBlockRow
	for rows.Next() {
		var block commentBlockRow
		if err := rows.Scan(&block.current, &block.excerpt); err != nil {
			t.Fatalf("scan a block of %s: %v", commentID, err)
		}
		blocks = append(blocks, block)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of %s: %v", commentID, err)
	}
	return blocks
}

func commentSearchVector(t *testing.T, database *store.Store, commentID string) string {
	t.Helper()
	var vector string
	if err := database.Pool.QueryRow(context.Background(),
		`select search::text from comments where id = $1`, commentID).Scan(&vector); err != nil {
		t.Fatalf("read the search vector of %s: %v", commentID, err)
	}
	return vector
}

func postEmbeddingWindows(t *testing.T, database *store.Store, ownerKey string) int {
	t.Helper()
	var windows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from embeddings where split_part(id, '#', 1) = $1
	`, ownerKey).Scan(&windows); err != nil {
		t.Fatalf("count the embedding windows of %s: %v", ownerKey, err)
	}
	return windows
}

func TestDeleteCommentClearsEveryCopyOfItsBody(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Delete a comment", "before")
	const body = "The first paragraph of the withdrawn claim.\n\nThe second paragraph of it."
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": body, "anchor": map[string]any{"artifact": "spec", "quote": "before"},
	}, "alice")
	if blocks := commentBlockRows(t, database, comment.ID); len(blocks) != 2 {
		t.Fatalf("the comment indexed %d blocks, want the body's two", len(blocks))
	}
	if vector := commentSearchVector(t, database, comment.ID); vector == "" {
		t.Fatalf("the comment's search vector is empty before the delete")
	}
	windowOwedItems(t, database)
	if windows := postEmbeddingWindows(t, database, "comment/"+comment.ID); windows == 0 {
		t.Fatalf("the comment holds no embedding window before the delete, so dropping them proves nothing")
	}

	deleted := deleteThreadComment(t, handler, comment.ID, "alice")
	if deleted.Body != "" || deleted.DeletedAt == nil || deleted.DeletedBy == nil || deleted.DeletedBy.ID != "alice" {
		t.Fatalf("the delete answered %#v, want an empty body with the mark", deleted)
	}

	stored := readThreadComment(t, handler, comment.ID)
	if stored.Body != "" || stored.DeletedAt == nil || stored.DeletedBy == nil {
		t.Fatalf("the comment reads back as %#v, want an empty body with the mark", stored)
	}
	if vector := commentSearchVector(t, database, comment.ID); vector != "" {
		t.Fatalf("the search vector after the delete = %q, want the empty vector the cleared body makes", vector)
	}
	for index, block := range commentBlockRows(t, database, comment.ID) {
		if block.current {
			t.Fatalf("block %d is still in the body after the delete", index)
		}
		if block.excerpt != "" {
			t.Fatalf("block %d keeps the excerpt %q, which a reply read would serve as its text", index, block.excerpt)
		}
	}
	projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, comment.ID)
	if projection["text"] != "" {
		t.Fatalf("the margin mark after the delete = %#v, want no text", projection)
	}
	if !strings.Contains(strings.Join(commentEventTypes(t, handler, issue.Key), ","), "comment.deleted") {
		t.Fatalf("the event log is missing comment.deleted")
	}
	windowOwedItems(t, database)
	if windows := postEmbeddingWindows(t, database, "comment/"+comment.ID); windows != 0 {
		t.Fatalf("the deleted comment keeps %d embedding windows, want none: a meaning search would reach it", windows)
	}
}

func TestAWriteOfAResolvedCommentBuildsItsRefreshEventFromTheWrite(t *testing.T) {
	t.Parallel()
	const claim, replaceWith, rewritten = "The withdrawn claim about beta.", "the withdrawn replacement", "The claim about beta, rewritten."
	for _, write := range []struct {
		name   string
		make   func(t *testing.T, rig *anchorRig) model.Comment
		run    func(t *testing.T, rig *anchorRig, id string)
		body   string
		absent []string
	}{
		{name: "the delete of a resolved comment", body: "", absent: []string{claim},
			make: func(t *testing.T, rig *anchorRig) model.Comment {
				comment := rig.comment(t, claim, "beta", nil)
				rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				return comment
			},
			run: func(t *testing.T, rig *anchorRig, id string) { deleteThreadComment(t, rig.handler, id, "alice") }},
		{name: "the delete of a rejected suggestion", body: "", absent: []string{"Suggested.", replaceWith},
			make: func(t *testing.T, rig *anchorRig) model.Comment {
				suggestion := rig.suggestion(t, "beta", replaceWith, nil)
				rig.post(t, "reject the suggestion", "/api/v1/comments/"+suggestion.ID+"/reject", map[string]any{})
				return suggestion
			},
			run: func(t *testing.T, rig *anchorRig, id string) { deleteThreadComment(t, rig.handler, id, "") }},
		{name: "the edit of a resolved comment", body: rewritten, absent: []string{claim},
			make: func(t *testing.T, rig *anchorRig) model.Comment {
				comment := rig.comment(t, claim, "beta", nil)
				rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				return comment
			},
			run: func(t *testing.T, rig *anchorRig, id string) {
				rig.postPatch(t, "edit the resolved comment's body", "/api/v1/comments/"+id, map[string]any{"body": rewritten})
			}},
	} {
		t.Run(write.name, func(t *testing.T) {
			rig := newPeerAnchorRig(t, anchorEventSpec)
			comment := write.make(t, rig)
			peerDeletesTheAnchoredBlock(t, rig)
			after := lastEventID(t, rig.database)

			write.run(t, rig, comment.ID)

			rows, err := rig.database.Pool.Query(context.Background(), `
				select id, payload from events
				where type = 'comment.anchor_refreshed' and payload->>'id' = $1 and id > $2 order by id
			`, comment.ID, after)
			if err != nil {
				t.Fatalf("read the comment.anchor_refreshed events of %s after the event %d: %v", comment.ID, after, err)
			}
			stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
				ID      int64
				Payload []byte
			}])
			if err != nil {
				t.Fatalf("read the comment.anchor_refreshed events of %s after the event %d: %v", comment.ID, after, err)
			}
			if len(stored) == 0 {
				t.Fatalf("the write stored no comment.anchor_refreshed of %s after the event %d", comment.ID, after)
			}
			for _, event := range stored {
				var payload struct {
					Body       string          `json:"body"`
					Suggestion json.RawMessage `json:"suggestion"`
					Anchor     *anchorFields   `json:"anchor"`
				}
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					t.Fatalf("decode the stored comment.anchor_refreshed %d %s: %v", event.ID, event.Payload, err)
				}
				if payload.Body != write.body {
					t.Errorf("the stored comment.anchor_refreshed %d carries the body %q, want %q, the body the write left", event.ID, payload.Body, write.body)
				}
				if len(payload.Suggestion) > 0 && string(payload.Suggestion) != "null" {
					t.Errorf("the stored comment.anchor_refreshed %d carries the suggestion %s, want none", event.ID, payload.Suggestion)
				}
				if payload.Anchor == nil || payload.Anchor.BlockID != nil {
					t.Errorf("the stored comment.anchor_refreshed %d carries the anchor %v, want one naming no block once the peer deleted it", event.ID, payload.Anchor)
				}
				for _, text := range write.absent {
					if strings.Contains(string(event.Payload), text) {
						t.Errorf("the stored comment.anchor_refreshed %d holds %q, text the write took away: %s", event.ID, text, event.Payload)
					}
				}
			}
		})
	}
}

func TestDeleteCommentClearsItsSuggestion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Delete a suggestion", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Say this instead.", "suggestion": map[string]string{"replace_with": "the replacement text"},
	}, "alice")
	if comment.Suggestion == nil {
		t.Fatalf("the comment was created with no suggestion: %#v", comment)
	}

	if deleted := deleteThreadComment(t, handler, comment.ID, "alice"); deleted.Suggestion != nil {
		t.Fatalf("the delete answered the suggestion %#v, want none", deleted.Suggestion)
	}
	stored := readThreadComment(t, handler, comment.ID)
	if stored.Suggestion != nil {
		t.Fatalf("the comment keeps the suggestion %#v after the delete", stored.Suggestion)
	}
}

func TestDeleteCommentKeepsEachReplysTextAndPlace(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Delete a root", "before")
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "the withdrawn root"}, "alice")
	reply := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the reply that stands", "reply_to": root.ID,
	}, "bob")

	deleteThreadComment(t, handler, root.ID, "alice")

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+root.ID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the deleted thread: status=%d body=%s", response.Code, response.Body.String())
	}
	read := decodeBody[commentRead](t, response)
	if read.Comment.Body != "" || read.Comment.DeletedAt == nil {
		t.Fatalf("the deleted root reads as %#v, want an empty body with the mark", read.Comment)
	}
	if len(read.Replies) != 1 || read.Replies[0].ID != reply.ID || read.Replies[0].Body != "the reply that stands" {
		t.Fatalf("the thread's replies = %#v, want the one reply with its own text", read.Replies)
	}
	if read.Replies[0].DeletedAt != nil {
		t.Fatalf("the reply carries the deleted mark %#v, which belongs to the root alone", read.Replies[0].DeletedAt)
	}

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list the issue's comments: status=%d body=%s", listed.Code, listed.Body.String())
	}
	comments := decodeBody[[]model.Comment](t, listed)
	if len(comments) != 2 || comments[0].ID != root.ID || comments[1].ID != reply.ID {
		t.Fatalf("the issue's comments = %#v, want the deleted root in its place with the reply after it", comments)
	}
}

func TestDeleteCommentFailsEachPendingMentionAttempt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Delete with a pending send", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "mentioning a session"}, "alice")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:s1', 1, 'steer', 's1', 'pending')
	`, comment.ID); err != nil {
		t.Fatalf("seed a pending attempt: %v", err)
	}

	deleteThreadComment(t, handler, comment.ID, "alice")

	var state, failure string
	if err := database.Pool.QueryRow(context.Background(), `
		select state, coalesce(error, '') from comment_deliveries
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID).Scan(&state, &failure); err != nil {
		t.Fatalf("read the attempt after the delete: %v", err)
	}
	if state != "failed" || failure != deletedPostDeliveryError {
		t.Fatalf("the attempt reads %q / %q, want failed with %q", state, failure, deletedPostDeliveryError)
	}

	receipts := issueEventsOfType(t, handler, issue.Key, "comment.delivery")
	if len(receipts) != 1 {
		t.Fatalf("the issue holds %d comment.delivery receipts, want the one the settle owes", len(receipts))
	}
	var payload struct {
		CommentID string `json:"comment_id"`
		Target    string `json:"target"`
		State     string `json:"state"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(receipts[0].Payload, &payload); err != nil {
		t.Fatalf("decode the comment.delivery receipt: %v", err)
	}
	if payload.CommentID != comment.ID || payload.Target != "session:s1" ||
		payload.State != "failed" || payload.Error != deletedPostDeliveryError {
		t.Fatalf("the receipt says %#v, want the failed attempt with its error", payload)
	}
}

func TestDeleteCommentIsAuthorOnlyAndFinal(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Who may delete", "before")
	agents := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the session's own comment", "actor": sessionActor(),
	}, "")

	person := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+agents.ID, nil, "alice")
	requireNotAuthor(t, "a person deletes a session's comment", person, "comment", "delete",
		"session session-0123456789abcdef", "person alice")
	other := sessionRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+agents.ID, map[string]any{
		"actor": map[string]any{"kind": "session", "id": "session-fedcba9876543210"},
	})
	requireNotAuthor(t, "another session deletes it", other, "comment", "delete",
		"session session-0123456789abcdef", "session session-fedcba9876543210")
	if stored := readThreadComment(t, handler, agents.ID); stored.Body != "the session's own comment" {
		t.Fatalf("the comment after the refused deletes = %q, want it untouched", stored.Body)
	}

	deleteThreadComment(t, handler, agents.ID, "")
	again := sessionRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+agents.ID, map[string]any{
		"actor": sessionActor(),
	})
	if again.Code != http.StatusConflict || !strings.Contains(again.Body.String(), `"code":"POST_DELETED"`) {
		t.Fatalf("a second delete: status=%d body=%s, want 409 POST_DELETED", again.Code, again.Body.String())
	}
}

func TestABlockReferenceToADeletedCommentNamesTheDeletion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Blocks of a deleted comment", "before")
	const withdrawn = "The second paragraph of the withdrawn claim."
	const standing = "The second paragraph of the claim that stands."
	withdrawnComment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\n" + withdrawn}, "alice")
	standingComment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Gamma.\n\n" + standing}, "alice")
	withdrawnRef := "dispatch://" + issue.Key + "/comment/" + withdrawnComment.ID + "#b-b2"
	standingRef := "dispatch://" + issue.Key + "/comment/" + standingComment.ID + "#b-b2"

	deleteThreadComment(t, handler, withdrawnComment.ID, "alice")

	deletion := `: this comment is deleted`
	for _, read := range []struct{ name, ref, want string }{
		{
			name: "the unpinned read of a deleted comment's block",
			ref:  withdrawnRef,
			want: `no block \"b2\" in comment ` + withdrawnComment.ID + deletion,
		},
		{
			name: "a pin to the revision that recorded a deleted comment's block",
			ref:  withdrawnRef + "@v1",
			want: `no block \"b2\" in comment ` + withdrawnComment.ID + " at revision 1" + deletion,
		},
	} {
		response := graphRequest(t, handler, url.Values{"to": {read.ref}})
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"NOT_FOUND"`) ||
			!strings.Contains(response.Body.String(), read.want) {
			t.Fatalf("%s: status=%d body=%s, want 404 NOT_FOUND saying %q", read.name, response.Code, response.Body.String(), read.want)
		}
	}
	pastRevision := graphRequest(t, handler, url.Values{"to": {withdrawnRef + "@v99"}})
	if body := pastRevision.Body.String(); pastRevision.Code != http.StatusNotFound ||
		!strings.Contains(body, "no revision 99 of comment "+withdrawnComment.ID) ||
		!strings.Contains(body, deletion) {
		t.Fatalf("a pin past a deleted comment's current revision: status=%d body=%s, want 404 naming the revision and saying %q", pastRevision.Code, body, deletion)
	}

	if node := readGraph(t, handler, url.Values{"to": {standingRef}}).Node; node.Text != standing || node.Pin != nil {
		t.Fatalf("the unpinned read of a standing comment's block = %#v, want the text %q and no pin", node, standing)
	}
	pinned := readGraph(t, handler, url.Values{"to": {standingRef + "@v1"}}).Node
	if pinned.Pin == nil || pinned.Pin.Text != standing || pinned.Pin.State != "unchanged" {
		t.Fatalf("the pinned read of a standing comment's block = %#v, want its text unchanged", pinned.Pin)
	}
}

func TestDeleteCommentRejectsItsPendingSuggestion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, quote, replaceWith, want string
		insert, closed                 bool
	}{
		{name: "a replace suggestion", quote: "quick", replaceWith: "slow", want: "The quick brown fox\n"},
		{name: "an insert suggestion", quote: "quick ", want: "The brown fox\n", insert: true},
		{name: "an insert suggestion on a closed issue", quote: "quick ", want: "The brown fox\n", insert: true, closed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database := browserDocumentService(t)
			issue := createInteractionIssue(t, handler, "TEST", "Delete a pending suggestion", "The quick brown fox")
			anchor := map[string]any{"artifact": "spec", "quote": test.quote}
			if test.insert {
				writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
					Kind:  docs.MarkSuggestion,
					ID:    "m-insert",
					Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
				}, test.quote)
				anchor = map[string]any{"artifact": "spec", "mark_id": "m-insert"}
			}
			comment := createThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Say this instead.", "anchor": anchor,
				"suggestion": map[string]string{"replace_with": test.replaceWith},
			}, "alice")
			if comment.Anchor == nil || comment.Suggestion == nil {
				t.Fatalf("the comment was created as %#v, want an anchored suggestion", comment)
			}
			if _, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkSuggestion, comment.Anchor.MarkID); err != nil {
				t.Fatalf("the suggestion's mark before the delete: %v, want it in the document", err)
			}
			if test.closed {
				closeIssue(t, handler, issue.Key)
			}

			deleted := deleteThreadComment(t, handler, comment.ID, "alice")
			if deleted.Body != "" || deleted.DeletedAt == nil || deleted.Suggestion != nil {
				t.Fatalf("the delete answered %#v, want an empty body with the mark and no suggestion", deleted)
			}
			if stored := readThreadComment(t, handler, comment.ID); stored.Body != "" || stored.DeletedAt == nil {
				t.Fatalf("the comment reads back as %#v, want an empty body with the mark", stored)
			}

			var markErr error
			if test.closed {
				_, markErr = documentService.SuggestionKind(docs.WithCommentMarks(context.Background()),
					issue.PrimaryArtifactID, comment.Anchor.MarkID)
			} else {
				_, markErr = documentService.VerifyMark(context.Background(),
					issue.PrimaryArtifactID, docs.MarkSuggestion, comment.Anchor.MarkID)
			}
			if !errors.Is(markErr, docs.ErrAnchorMissing) {
				t.Fatalf("the suggestion's mark after the delete = %v, want it gone from the document", markErr)
			}
			markdown, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			if err != nil || markdown != test.want {
				t.Fatalf("the document after the delete = %q (%v), want %q", markdown, err, test.want)
			}
		})
	}
}

type storedCommentEvent struct {
	eventType string
	raw       string
	payload   map[string]any
}

func storedCommentEvents(t *testing.T, database *store.Store, commentID string, afterID int64) []storedCommentEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, payload::text from events where payload->>'id' = $1 and id > $2 order by id
	`, commentID, afterID)
	if err != nil {
		t.Fatalf("read the stored events of %s: %v", commentID, err)
	}
	defer rows.Close()
	var stored []storedCommentEvent
	for rows.Next() {
		var event storedCommentEvent
		if err := rows.Scan(&event.eventType, &event.raw); err != nil {
			t.Fatalf("scan a stored event of %s: %v", commentID, err)
		}
		if err := json.Unmarshal([]byte(event.raw), &event.payload); err != nil {
			t.Fatalf("decode the stored %s of %s: %v", event.eventType, commentID, err)
		}
		stored = append(stored, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored events of %s: %v", commentID, err)
	}
	return stored
}

func payloadAnchorQuote(payload map[string]any) (string, bool) {
	anchor, ok := payload["anchor"].(map[string]any)
	if !ok {
		return "", false
	}
	quote, ok := anchor["quote"].(string)
	return quote, ok
}

func TestDeletingAPendingInsertSuggestionClearsTheQuoteOfItsWords(t *testing.T) {
	t.Parallel()
	const words = "zarquoninserted"
	const body = "Say this instead, glorbwithdrawn."
	const replacement = "frobnicatedslow"
	routes := []struct {
		name   string
		remove func(t *testing.T, handler http.Handler, id string) []string
	}{
		{name: "through v1", remove: func(t *testing.T, handler http.Handler, id string) []string {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("delete comment %s: status=%d body=%s", id, response.Code, response.Body.String())
			}
			return []string{response.Body.String()}
		}},
		{name: "through v2 and its keyed repeat", remove: func(t *testing.T, handler http.Handler, id string) []string {
			t.Helper()
			var answers []string
			for range 2 {
				response := keyedRequest(t, handler, http.MethodDelete, "/api/v2/comments/"+id, nil, "alice", "delete-"+id)
				if response.Code != http.StatusOK {
					t.Fatalf("delete comment %s through v2: status=%d body=%s", id, response.Code, response.Body.String())
				}
				answers = append(answers, response.Body.String())
			}
			return answers
		}},
	}
	for _, test := range []struct {
		name               string
		insert, suggestion bool
		quoteBefore, quote string
		orphaned           bool
	}{
		{name: "a pending insert suggestion", insert: true, suggestion: true, quoteBefore: words + " ", quote: "", orphaned: true},
		{name: "a pending replace suggestion", suggestion: true, quoteBefore: words, quote: words, orphaned: true},
		{name: "a comment with no suggestion", quoteBefore: words, quote: words},
	} {
		for _, route := range routes {
			t.Run(test.name+" "+route.name, func(t *testing.T) {
				documentService, handler, database := browserDocumentService(t)
				issue := createInteractionIssue(t, handler, "TEST", "Delete "+test.name, "The "+words+" brown fox")
				input := map[string]any{"body": body, "anchor": map[string]any{"artifact": "spec", "quote": words}}
				if test.suggestion {
					input["suggestion"] = map[string]string{"replace_with": replacement}
				}
				if test.insert {
					writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
						Kind:  docs.MarkSuggestion,
						ID:    "m-insert",
						Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
					}, words+" ")
					input["anchor"] = map[string]any{"artifact": "spec", "mark_id": "m-insert"}
					input["suggestion"] = map[string]string{"replace_with": words + " "}
				}
				comment := createThreadComment(t, handler, issue.Key, input, "alice")
				witness := createThreadComment(t, handler, issue.Key, map[string]any{
					"body": "Is it a fox?", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
				}, "alice")
				before := readThreadComment(t, handler, comment.ID)
				if before.Anchor == nil || before.Anchor.Quote != test.quoteBefore || before.Anchor.Orphaned ||
					before.Anchor.BlockID == nil || before.AnchorBlock == nil {
					t.Fatalf("the comment before the delete = %#v (anchor_block %#v), want the quote %q on a placed block",
						before.Anchor, before.AnchorBlock, test.quoteBefore)
				}
				requireKept := func(what string, anchor *model.Anchor) {
					t.Helper()
					if anchor == nil {
						t.Errorf("%s carries no anchor, want the one the comment had", what)
						return
					}
					if anchor.ArtifactID != before.Anchor.ArtifactID || anchor.MarkID != before.Anchor.MarkID ||
						anchor.BlockID == nil || *anchor.BlockID != *before.Anchor.BlockID {
						t.Errorf("%s anchor = %#v, want the document, mark and block of %#v", what, anchor, before.Anchor)
					}
					if anchor.Quote != test.quote {
						t.Errorf("%s anchor quote = %q, want %q", what, anchor.Quote, test.quote)
					}
				}
				requireRead := func(what string, read model.Comment) {
					t.Helper()
					requireKept(what, read.Anchor)
					if read.Anchor != nil && read.Anchor.Orphaned != test.orphaned {
						t.Errorf("%s anchor orphaned = %t, want %t", what, read.Anchor.Orphaned, test.orphaned)
					}
					if read.AnchorBlock == nil || !reflect.DeepEqual(read.AnchorBlock, before.AnchorBlock) {
						t.Errorf("%s anchor_block = %#v, want %#v", what, read.AnchorBlock, before.AnchorBlock)
					}
				}
				requireNoWords := func(what, text string) {
					t.Helper()
					if test.insert && strings.Contains(text, words) {
						t.Errorf("%s gives the deleted insert suggestion's words %q: %s", what, words, text)
					}
				}
				requireNoBody := func(what, text string) {
					t.Helper()
					if strings.Contains(text, body) {
						t.Errorf("%s gives the deleted body %q: %s", what, body, text)
					}
					if test.suggestion && !test.insert && strings.Contains(text, replacement) {
						t.Errorf("%s gives the deleted suggestion's replacement %q: %s", what, replacement, text)
					}
				}
				readRaw := func() string {
					t.Helper()
					response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("read comment: status=%d body=%s", response.Code, response.Body.String())
					}
					return response.Body.String()
				}

				beforeDelete := lastEventID(t, database)
				for index, answer := range route.remove(t, handler, comment.ID) {
					what := fmt.Sprintf("the delete's answer %d", index+1)
					var deleted model.Comment
					if err := json.Unmarshal([]byte(answer), &deleted); err != nil {
						t.Fatalf("decode %s: %v", what, err)
					}
					requireKept(what, deleted.Anchor)
					requireNoWords(what, answer)
					requireNoBody(what, answer)
				}
				requireRead("the read after the delete", readThreadComment(t, handler, comment.ID))
				requireNoWords("the read after the delete", readRaw())

				stored := storedCommentEvents(t, database, comment.ID, beforeDelete)
				deletes := 0
				for _, event := range stored {
					requireNoWords("the stored "+event.eventType+" the delete wrote", event.raw)
					requireNoBody("the stored "+event.eventType+" the delete wrote", event.raw)
					if event.eventType != "comment.deleted" {
						continue
					}
					deletes++
					if quote, ok := payloadAnchorQuote(event.payload); !ok || quote != test.quote {
						t.Errorf("the stored comment.deleted anchor quote = %q (carried %t), want %q", quote, ok, test.quote)
					}
				}
				if deletes != 1 {
					t.Errorf("the delete stored %d comment.deleted events, want one", deletes)
				}
				for _, event := range storedCommentEvents(t, database, comment.ID, 0) {
					if event.eventType != "comment.created" {
						continue
					}
					if quote, _ := payloadAnchorQuote(event.payload); quote != test.quoteBefore {
						t.Fatalf("the stored comment.created anchor quote = %q, want the %q it was written with", quote, test.quoteBefore)
					}
				}
				read := 0
				for _, event := range decodedIssueEvents(t, handler, issue.Key) {
					if event.Payload["id"] != comment.ID {
						continue
					}
					quote, ok := payloadAnchorQuote(event.Payload)
					if !ok {
						continue
					}
					read++
					if quote != test.quote {
						t.Errorf("the event log's %s anchor quote = %q, want %q", event.Type, quote, test.quote)
					}
					encoded, err := json.Marshal(event.Payload)
					if err != nil {
						t.Fatalf("encode the event log's %s: %v", event.Type, err)
					}
					requireNoWords("the event log's "+event.Type, string(encoded))
				}
				if read < 2 {
					t.Errorf("the event log reads %d anchored events of the comment, want its creation and its delete", read)
				}

				beforeEdit := lastEventID(t, database)
				if response := editDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
					"ops": []map[string]any{{"op": "replace", "find": "fox", "with": "dog"}},
				}); response.Code != http.StatusOK {
					t.Fatalf("edit the document after the delete: status=%d body=%s", response.Code, response.Body.String())
				}
				refreshed := 0
				for _, event := range storedCommentEvents(t, database, witness.ID, beforeEdit) {
					if event.eventType == "comment.anchor_refreshed" {
						refreshed++
					}
				}
				if refreshed != 1 {
					t.Fatalf("the edit stored %d comment.anchor_refreshed events of the standing comment, want one: no refresh ran", refreshed)
				}
				requireRead("the read after the refresh", readThreadComment(t, handler, comment.ID))
				requireNoWords("the read after the refresh", readRaw())
				for _, event := range storedCommentEvents(t, database, comment.ID, beforeEdit) {
					requireNoWords("the stored "+event.eventType+" the refresh wrote", event.raw)
					requireNoBody("the stored "+event.eventType+" the refresh wrote", event.raw)
				}
			})
		}
	}
}

func TestAnAnchorRefreshAfterTheDeleteStoresTheDeleteMark(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Refresh a deleted comment", "The quick brown fox")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the fox.", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
	}, "alice")
	deleteThreadComment(t, handler, comment.ID, "alice")

	beforeEdit := lastEventID(t, database)
	if response := editDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "fox", "with": "dog"}},
	}); response.Code != http.StatusOK {
		t.Fatalf("edit the document after the delete: status=%d body=%s", response.Code, response.Body.String())
	}
	var refreshes []storedCommentEvent
	for _, event := range storedCommentEvents(t, database, comment.ID, beforeEdit) {
		if event.eventType == "comment.anchor_refreshed" {
			refreshes = append(refreshes, event)
		}
	}
	if len(refreshes) != 1 {
		t.Fatalf("the edit stored %d comment.anchor_refreshed events of the deleted comment, want one", len(refreshes))
	}
	payload := refreshes[0].payload
	deletedBy, _ := payload["deleted_by"].(map[string]any)
	if payload["deleted_at"] == nil || deletedBy == nil || deletedBy["id"] != "alice" || payload["body"] != "" {
		t.Fatalf("the stored comment.anchor_refreshed of the deleted comment = %s, want an empty body with the delete mark", refreshes[0].raw)
	}
}

func TestDeleteCommentWithAnOrphanedSuggestionStands(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "Delete an orphaned suggestion", "The quick brown fox")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Use red.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
		"suggestion": map[string]string{"replace_with": "red"},
	}, "alice")
	writeBrowserDocument(t, documentService, issue.PrimaryArtifactID, "The quick fox\n")
	if before := readThreadComment(t, handler, comment.ID); before.Anchor == nil || before.Anchor.Orphaned {
		t.Fatalf("the comment before the delete = %#v, want an anchor not yet known to be orphaned", before.Anchor)
	}

	deleted := deleteThreadComment(t, handler, comment.ID, "alice")
	if deleted.Body != "" || deleted.DeletedAt == nil || deleted.Anchor == nil || !deleted.Anchor.Orphaned {
		t.Fatalf("the delete answered %#v, want an empty body with the mark and an orphaned anchor", deleted)
	}
	stored := readThreadComment(t, handler, comment.ID)
	if stored.Body != "" || stored.DeletedAt == nil || stored.Suggestion != nil {
		t.Fatalf("the comment reads back as %#v, want an empty body with the mark and no suggestion", stored)
	}
	if stored.Anchor == nil || !stored.Anchor.Orphaned {
		t.Fatalf("the deleted comment's anchor = %#v, want the orphaning recorded", stored.Anchor)
	}
}

func TestADeletedAcceptedSuggestionLeavesNoPartOfItsBodyInTheDocumentRead(t *testing.T) {
	t.Parallel()
	_, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "Delete an accepted suggestion", "The quick brown fox")
	const phrase = "zarquonacceptedrationale"
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Say this instead, " + phrase + ".", "anchor": map[string]any{"artifact": "spec", "quote": "quick"},
		"suggestion": map[string]string{"replace_with": "slow"},
	}, "alice")
	accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if before := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID, nil, "alice"); !strings.Contains(before.Body.String(), phrase) {
		t.Fatalf("the document read before the delete holds no %q, so this row cannot fail: %s", phrase, before.Body.String())
	}

	deleteThreadComment(t, handler, comment.ID, "alice")

	if after := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID, nil, "alice"); strings.Contains(after.Body.String(), phrase) {
		t.Fatalf("GET /api/v1/artifacts/%s after the delete still gives the deleted comment's text %q: %s",
			issue.PrimaryArtifactID, phrase, after.Body.String())
	}
}

func TestAKeyedReplayAfterTheDeleteGivesNoPartOfTheBody(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Replay a resolve of a deleted comment", "before")
	const phrase = "zarquonkeyedresolve"
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Resolve me, " + phrase + "."}, "alice")
	target := "/api/v1/comments/" + comment.ID + "/resolve"
	first := keyedRequest(t, handler, http.MethodPost, target, map[string]any{}, "alice", "resolve-then-delete")
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), phrase) {
		t.Fatalf("the first resolve: status=%d body=%s, want 200 with the body, so this row can fail", first.Code, first.Body.String())
	}

	deleteThreadComment(t, handler, comment.ID, "alice")

	again := keyedRequest(t, handler, http.MethodPost, target, map[string]any{}, "alice", "resolve-then-delete")
	if strings.Contains(again.Body.String(), phrase) {
		t.Fatalf("the repeat of the key after the delete (status %d) gives the deleted comment's text %q: %s",
			again.Code, phrase, again.Body.String())
	}
}

func TestAKeyedRelatedCheckRepeatedAfterTheDeleteGivesNoSnippetOfThePost(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A related check of a deleted comment", "before")
	const phrase = "zarquonquokkatelemetry"
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": phrase + " calibration drifted overnight."}, "alice")
	refreshTermStats(t, database, "TEST")
	check := map[string]any{"title": phrase + " calibration", "keywords_only": true}
	first := keyedRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/related", check, "alice", "related-then-delete")
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), phrase) {
		t.Fatalf("the first check: status=%d body=%s, want 200 with a snippet of the comment, so this row can fail", first.Code, first.Body.String())
	}

	deleteThreadComment(t, handler, comment.ID, "alice")

	again := keyedRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/related", check, "alice", "related-then-delete")
	if strings.Contains(again.Body.String(), phrase) {
		t.Fatalf("the repeat of the check's key after the delete (status %d) gives the deleted comment's text %q: %s",
			again.Code, phrase, again.Body.String())
	}
}

func TestAKeyedDocumentRenameRepeatedAfterTheDeleteGivesNoVersionNamedAfterTheBody(t *testing.T) {
	t.Parallel()
	_, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "Rename a document an accepted suggestion named", "The quick brown fox")
	const phrase = "zarquonrenamedversion"
	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "notes.md", "content": "alpha bravo charlie"}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload notes.md: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	var notes struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded.Body.Bytes(), &notes); err != nil || notes.Artifact.ID == "" {
		t.Fatalf("decode the upload's answer (%v): %s", err, uploaded.Body.String())
	}
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Say this instead, " + phrase + ".", "anchor": map[string]any{"artifact": notes.Artifact.Slug, "quote": "alpha"},
		"suggestion": map[string]string{"replace_with": "omega"},
	}, "alice")
	if accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	target := "/api/v1/artifacts/" + notes.Artifact.ID
	rename := map[string]any{"name": "renamed-notes.md"}
	first := keyedRequest(t, handler, http.MethodPatch, target, rename, "alice", "rename-then-delete")
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), phrase) {
		t.Fatalf("the first rename: status=%d body=%s, want 200 with the version the accept named, so this row can fail", first.Code, first.Body.String())
	}

	deleteThreadComment(t, handler, comment.ID, "alice")

	again := keyedRequest(t, handler, http.MethodPatch, target, rename, "alice", "rename-then-delete")
	if strings.Contains(again.Body.String(), phrase) {
		t.Fatalf("the repeat of the rename's key after the delete (status %d) gives the deleted suggestion's text %q: %s",
			again.Code, phrase, again.Body.String())
	}
}

func TestAKeptRefusalRepeatedAfterTheDeleteOfThePostItNamesIsTheSameRefusal(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A refusal naming a parent that is then deleted", "before")
	parent := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A parent of one paragraph."}, "alice")
	target := "/api/v1/issues/" + issue.Key + "/comments"
	reply := map[string]any{"body": "A reply to a block the parent lacks.", "reply_to": parent.ID, "reply_to_block": "b9"}
	first := keyedRequest(t, handler, http.MethodPost, target, reply, "alice", "refusal-then-delete")
	if first.Code != http.StatusBadRequest || !strings.Contains(first.Body.String(), "INVALID_COMMENT") {
		t.Fatalf("the first reply: status=%d body=%s, want 400 INVALID_COMMENT, so this row can fail", first.Code, first.Body.String())
	}

	deleteThreadComment(t, handler, parent.ID, "alice")

	again := keyedRequest(t, handler, http.MethodPost, target, reply, "alice", "refusal-then-delete")
	if again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Fatalf("the repeat of the refused reply's key after the parent's delete answered %d %s, want the refusal it was given, %d %s",
			again.Code, again.Body.String(), first.Code, first.Body.String())
	}
}
