package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// commentListVariants are the four answers one comment list gives: with and without its display
// trees, each compressed and plain.
var commentListVariants = []listReadOptions{{trees: true, gzip: true}, {trees: true}, {gzip: true}, {}}

// commentListBody is the answer's JSON, inflated where it came compressed.
func commentListBody(t *testing.T, response *httptest.ResponseRecorder, what string) []byte {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	if response.Header().Get("Content-Encoding") != compressedEncoding {
		return response.Body.Bytes()
	}
	reader, err := gzip.NewReader(bytes.NewReader(response.Body.Bytes()))
	if err != nil {
		t.Fatalf("%s: the answer says gzip and is no gzip stream: %v", what, err)
	}
	inflated, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("%s: the compressed answer does not inflate: %v", what, err)
	}
	return inflated
}

// requireKeptListAsBuilt fails unless each variant of the list at target, read while the server
// keeps a list for it, answers byte for byte what the whole build of the list answers now. Each
// variant's first read after a write is built from the kept list, or, where fromKept is false,
// whole, which the cache's counts say; the whole build follows once the kept lists and kept
// answers are dropped, and leaves the list it built kept for the next write.
func requireKeptListAsBuilt(t *testing.T, served *server, handler http.Handler, target, write string, fromKept bool) {
	t.Helper()
	kept := make([][]byte, len(commentListVariants))
	for index, variant := range commentListVariants {
		updated, built := served.commentLists.updated.Load(), served.commentLists.built.Load()
		what := fmt.Sprintf("GET %s (trees %t, gzip %t) after %s", target, variant.trees, variant.gzip, write)
		kept[index] = commentListBody(t, listRead(t, handler, target, variant), what)
		switch {
		case !variant.gzip:
		case fromKept && served.commentLists.updated.Load() == updated:
			t.Fatalf("%s was not built from the list the server kept", what)
		case !fromKept && served.commentLists.built.Load() == built:
			t.Fatalf("%s was not built whole", what)
		}
	}
	served.commentLists.forget()
	served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
	for index, variant := range commentListVariants {
		what := fmt.Sprintf("GET %s (trees %t, gzip %t) after %s", target, variant.trees, variant.gzip, write)
		whole := commentListBody(t, listRead(t, handler, target, variant), what+", built whole")
		if !bytes.Equal(kept[index], whole) {
			t.Fatalf("%s answers, from the kept list, other bytes than the whole build:\n\tkept:  %s\n\twhole: %s",
				what, abbreviate(kept[index]), abbreviate(whole))
		}
	}
}

// abbreviate is the first part of an answer, for a failure's message.
func abbreviate(answer []byte) string {
	if len(answer) > 600 {
		return string(answer[:600]) + "…"
	}
	return string(answer)
}

// Every write a comment list shows is read by the next build from the kept list: each kind of
// write raises the mark of the comment it writes (migration 20261213074229), and a write that
// raised none would leave the kept row stale, so that build would answer other bytes than the
// whole one. The reply to a block shows the block's text, which a write of the post holding the
// block changes with no write of the reply, so every build reads that block again. A list's
// watermark that went back, as a database restored under a running server takes it back, has
// the next read build the list whole, since what was written since may carry marks below the kept
// watermark.
func TestAKeptCommentListAnswersWhatTheWholeBuildAnswers(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "KEPTL")
	handler, served := world.handler, world.served
	database := served.deps.Store
	target := commentListOf(world.issue)
	parent := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta."})
	ask := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+world.issue+"/asks", map[string]any{
		"question": "Which day do we ship?\n\nThe second paragraph of the question.",
		"options":  []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}},
	})).ID
	world.settle(t)
	// Each variant read once, so each has a list kept before the first write.
	for _, variant := range commentListVariants {
		commentListBody(t, listRead(t, handler, target, variant), "GET "+target+" before any write")
	}

	var written, onParent string
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	steps := []struct {
		write string
		do    func()
		whole bool
	}{
		{write: "a comment was written", do: func() {
			written = world.comment(t, map[string]any{"body": "A **second** comment, written after the list was kept."})
		}},
		{write: "a reply named a block of the first comment", do: func() {
			onParent = world.comment(t, map[string]any{"body": "On beta.", "reply_to": parent, "reply_to_block": "b2"})
		}},
		{write: "the first comment was edited, which rewrites the block its reply shows and writes no row of the reply", do: func() {
			asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+parent, map[string]any{"body": "Alpha.\n\nBeta, rewritten."}, "alice")
		}},
		{write: "a reply named a part of the ask", do: func() {
			world.comment(t, map[string]any{"body": "Monday works.", "ask_id": ask, "reply_to_block": "b2"})
		}},
		{write: "the ask was reworded, which rewrites the part its reply shows", do: func() {
			asOfSessionWrite(t, handler, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
				"question": "Which day do we ship?\n\nThe second paragraph, reworded.",
			})
		}},
		{write: "the second comment was resolved", do: func() {
			asOfWrite(t, handler, http.MethodPost, "/api/v1/comments/"+written+"/resolve", map[string]any{}, "alice")
		}},
		{write: "the second comment was reopened", do: func() {
			asOfWrite(t, handler, http.MethodPost, "/api/v1/comments/"+written+"/reopen", map[string]any{}, "alice")
		}},
		{write: "a mention row was written", do: func() {
			exec(`insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, 'session:s1', 'steer', 's1')`, written)
		}},
		{write: "a delivery attempt was claimed", do: func() {
			comment := model.Comment{ID: written, IssueKey: &world.issue}
			tx, err := served.begin(ctx)
			if err != nil {
				t.Fatalf("open the claim's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := openCommentDeliveryAttempt(ctx, tx, comment, ResolvedMention{Target: "session:s1", Delivery: "steer"}); err != nil {
				t.Fatalf("claim the delivery attempt: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the claim: %v", err)
			}
		}},
		{write: "the delivery attempt failed", do: func() {
			exec(`update comment_deliveries set state = 'failed', error = 'refused', claimed_at = null where comment_id = $1`, written)
		}},
		{write: "the delivery attempt was removed", do: func() { exec(`delete from comment_deliveries where comment_id = $1`, written) }},
		{write: "the mention row was removed", do: func() { exec(`delete from comment_mentions where comment_id = $1`, written) }},
		{write: "the reply to the block was deleted by its author", do: func() {
			asOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+onParent, nil, "alice")
		}},
		{write: "the second comment's row was deleted", do: func() { exec(`delete from comments where id = $1`, written) }},
		{write: "the list's watermark started again and a comment was written", do: func() {
			exec(`truncate table comment_watermarks`)
			world.comment(t, map[string]any{"body": "A comment written once the watermark started again."})
		}, whole: true},
		{write: "a comment was written after the list was built whole", do: func() {
			world.comment(t, map[string]any{"body": "A comment written after the whole build."})
		}},
	}
	for _, step := range steps {
		step.do()
		world.settle(t)
		requireKeptListAsBuilt(t, served, handler, target, step.write, !step.whole)
	}
}

// A comment list's compressed answer is its pieces in one deflate stream, and it inflates to the
// plain answer byte for byte: after the first build, after a row in a full piece is rewritten,
// and after rows are added at the end. The full pieces the change leaves alone are not
// compressed again.
func TestACommentListsCompressedAnswerInflatesToItsPlainAnswer(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 13, 0, 0, 0, 0, time.UTC)
	row := func(index int, words string) *commentListRow {
		encoded, err := json.Marshal(map[string]any{"index": index, "body": strings.Repeat(words, 1+index%7)})
		if err != nil {
			t.Fatal(err)
		}
		return &commentListRow{id: fmt.Sprintf("%08d-0000-0000-0000-000000000000", index), createdAt: start.Add(time.Duration(index) * time.Second), encoded: encoded}
	}
	words := strings.Repeat("a comment's words, with <html> and \"quotes\" in them ", 200)
	rows := make([]*commentListRow, 120)
	for index := range rows {
		rows[index] = row(index, words)
	}
	requireInflates := func(list *commentList, what string) {
		t.Helper()
		var want bytes.Buffer
		values := make([]json.RawMessage, len(list.rows))
		for index, row := range list.rows {
			values[index] = row.encoded
		}
		if err := json.NewEncoder(&want).Encode(values); err != nil {
			t.Fatal(err)
		}
		if plain := list.plain(); !bytes.Equal(plain, want.Bytes()) || len(plain) != list.size {
			t.Fatalf("%s: the plain answer is %d bytes (size says %d), want the %d the list's encoder writes",
				what, len(plain), list.size, want.Len())
		}
		reader, err := gzip.NewReader(bytes.NewReader(list.gzipped()))
		if err != nil {
			t.Fatalf("%s: the compressed answer is no gzip stream: %v", what, err)
		}
		inflated, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("%s: the compressed answer does not inflate: %v", what, err)
		}
		if !bytes.Equal(inflated, want.Bytes()) {
			t.Fatalf("%s: the compressed answer inflates to %d bytes, want the plain answer's %d", what, len(inflated), want.Len())
		}
	}

	first := newCommentList(1, start, rows, nil)
	if len(first.pieces) < 3 {
		t.Fatalf("%d rows of %d bytes were compressed in %d pieces; this case needs several", len(rows), first.size, len(first.pieces))
	}
	requireInflates(first, "the first build")

	changed := append([]*commentListRow(nil), rows...)
	changed[len(rows)/2] = row(len(rows)/2, "a rewritten comment ")
	for index := len(rows); index < len(rows)+5; index++ {
		changed = append(changed, row(index, words))
	}
	next := newCommentList(2, start, changed, first.pieces)
	requireInflates(next, "a build after a row was rewritten and rows were added")
	if &next.pieces[0].deflated[0] != &first.pieces[0].deflated[0] {
		t.Error("the first piece, which the change left alone, was compressed again")
	}

	empty := newCommentList(3, start, nil, nil)
	if got := string(empty.plain()); got != "[]\n" || empty.size != len(got) {
		t.Fatalf("the empty list answers %q (size %d), want %q", got, empty.size, "[]\n")
	}
}
