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
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// commentListVariants are the four answers one comment list gives: with and without its display
// trees, each compressed and plain.
var commentListVariants = []listReadOptions{{trees: true, gzip: true}, {trees: true}, {gzip: true}, {}}

// browserListRead is the read of a list a browser makes: with its display trees, taking gzip.
var browserListRead = listReadOptions{trees: true, gzip: true}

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

// The whole read is the byte oracle for kept lists: the list's loader, shaper and encoder run for
// who without reading anything the server kept.
func wholeCommentList(t *testing.T, served *server, who model.Actor, owner owner, filter string, trees bool) []byte {
	t.Helper()
	ctx := context.Background()
	comments, err := served.loadOwnerComments(ctx, served.deps.Store.Pool, everyReader, who, owner, filter)
	if err != nil {
		t.Fatalf("read the list whole: %v", err)
	}
	reader := served.readDisplayTrees(ctx, trees)
	reads := shapedComments(comments, reader)
	reader.resolve()
	encoded, err := encodeListAnswer(reads)
	if err != nil {
		t.Fatalf("encode the list whole: %v", err)
	}
	return encoded
}

// sharesRows says whether after holds a row of before. A build from a kept list keeps every row
// of it that no mark names, and a whole build makes every row afresh, so a list that shares a row
// with the one kept before its build was built from it.
func sharesRows(before, after *commentList) bool {
	if before == nil || after == nil {
		return false
	}
	held := make(map[*commentListRow]bool, len(before.rows))
	for _, row := range before.rows {
		held[row] = true
	}
	for _, row := range after.rows {
		if held[row] {
			return true
		}
	}
	return false
}

// commentListCacheHolds is what cache is charged, how many lists it keeps and how many it has
// dropped since its map was last made, read under its lock.
func commentListCacheHolds(cache *commentListCache) (held int64, lists, evicted int) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.held, len(cache.items), cache.evicted
}

// Row sharing distinguishes an update from a whole build; byte equality alone cannot.
func requireKeptListAsBuilt(t *testing.T, served *server, handler http.Handler, issue, write string, fromKept bool) {
	t.Helper()
	target := commentListOf(issue)
	for _, variant := range commentListVariants {
		what := fmt.Sprintf("GET %s (trees %t, gzip %t) after %s", target, variant.trees, variant.gzip, write)
		key := commentListKey{owner: issue, trees: variant.trees}
		before := served.commentLists.get(key)
		kept := commentListBody(t, listRead(t, handler, target, variant), what)
		if variant.gzip {
			switch shared := sharesRows(before, served.commentLists.get(key)); {
			case fromKept && !shared:
				t.Fatalf("%s was not built from the list the server kept", what)
			case !fromKept && shared:
				t.Fatalf("%s was not built whole", what)
			}
		}
		if whole := wholeCommentList(t, served, privateNodeAuthor(), issueOwner(issue), "", variant.trees); !bytes.Equal(kept, whole) {
			t.Fatalf("%s answers other bytes than the list read whole:\n\tkept:  %s\n\twhole: %s",
				what, abbreviate(kept), abbreviate(whole))
		}
	}
}

// The browser's gzip read must build from the expected source as well as match the whole read.
func requireBrowserListBuilt(t *testing.T, world *asOfThreadWorld, what string, fromKept bool) {
	t.Helper()
	target := commentListOf(world.issue)
	key := commentListKey{owner: world.issue, trees: true}
	before := world.served.commentLists.get(key)
	read := commentListBody(t, listRead(t, world.handler, target, browserListRead), "GET "+target+" "+what)
	switch shared := sharesRows(before, world.served.commentLists.get(key)); {
	case fromKept && !shared:
		t.Fatalf("GET %s %s was not built from the list the server kept", target, what)
	case !fromKept && shared:
		t.Fatalf("GET %s %s was not built whole", target, what)
	}
	if whole := wholeCommentList(t, world.served, privateNodeAuthor(), issueOwner(world.issue), "", true); !bytes.Equal(read, whole) {
		t.Fatalf("GET %s %s answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s",
			target, what, abbreviate(read), abbreviate(whole))
	}
}

// claimCommentDelivery opens a delivery attempt of comment on issue through
// openCommentDeliveryAttempt, as a comment's write opens one: a write of the comment's side table,
// which moves its mark.
func claimCommentDelivery(t *testing.T, served *server, issue, comment string) {
	t.Helper()
	ctx := context.Background()
	tx, err := served.begin(ctx)
	if err != nil {
		t.Fatalf("open the claim's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := openCommentDeliveryAttempt(ctx, tx, model.Comment{ID: comment, IssueKey: &issue}, ResolvedMention{Target: "session:s1", Delivery: "steer"}, nil); err != nil {
		t.Fatalf("claim the delivery attempt: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the claim: %v", err)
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
// block changes with no write of the reply, so every build reads that block again. The texts hold
// characters the list's encoder escapes, which an encoder of the kept rows that wrote them as they
// are would not. The watermark's table truncated, as a restore truncates it, gives it new storage
// (commentListStamp), so the next read builds the list whole.
func TestAKeptCommentListAnswersWhatTheWholeBuildAnswers(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "KEPTL")
	handler, served := world.handler, world.served
	database := served.deps.Store
	target := commentListOf(world.issue)
	parent := world.comment(t, map[string]any{"body": "Alpha & <omega>.\n\nBeta."})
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
			asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+parent, map[string]any{"body": "Alpha & <omega>.\n\nBeta, rewritten."}, "alice")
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
		{write: "the second comment was reopened, which moves the mark at the kept watermark", do: func() {
			asOfWrite(t, handler, http.MethodPost, "/api/v1/comments/"+written+"/reopen", map[string]any{}, "alice")
		}},
		{write: "a mention row was written", do: func() {
			exec(`insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, 'session:s1', 'steer', 's1')`, written)
		}},
		{write: "a delivery attempt was claimed", do: func() { claimCommentDelivery(t, served, world.issue, written) }},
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
		requireKeptListAsBuilt(t, served, handler, world.issue, step.write, !step.whole)
	}
}

// keptRowOf is the row of comment id that list holds, or nil.
func keptRowOf(list *commentList, id string) *commentListRow {
	if list == nil {
		return nil
	}
	for _, row := range list.rows {
		if row.id == id {
			return row
		}
	}
	return nil
}

// questionDocumentOf is the question_document member of the row of comment id in answer, a comment
// list's JSON: the document's id, "null" where the row names none, and "absent" where the row holds
// no such member.
func questionDocumentOf(t *testing.T, answer []byte, id, what string) string {
	t.Helper()
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(answer, &rows); err != nil {
		t.Fatalf("%s: decode the list: %v", what, err)
	}
	for _, row := range rows {
		var rowID string
		if err := json.Unmarshal(row["id"], &rowID); err != nil || rowID != id {
			continue
		}
		member, named := row["question_document"]
		if !named {
			return "absent"
		}
		var document *string
		if err := json.Unmarshal(member, &document); err != nil {
			t.Fatalf("%s: decode the question_document of comment %s: %v", what, id, err)
		}
		if document == nil {
			return "null"
		}
		return *document
	}
	t.Fatalf("%s holds no row of comment %s", what, id)
	return ""
}

// A row of a comment list names the document its comment's body resolves against for the reader
// (question_document), so a list kept from one reader's read is answered to another only once each
// row whose documents another reader may read otherwise is read again for the other: such a row is
// built again, and a row every reader reads alike is kept. alice keeps a document reserved for her,
// which the comment on it names to her and to bob not at all; the comment on the issue names one
// document to both. alice reads, then bob, then alice, then bob, each answered the list read whole
// for the reader and each built from the list kept before it. Then the document opens to bob, a
// write of its visibility alone, which marks the comment that names it, and bob's next read names
// it.
func TestAKeptCommentListAnswersEachReaderTheDocumentsTheReaderResolvesAgainst(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "KEPTR")
	handler, served := world.handler, world.served
	private := uploadDocument(t, handler, "/api/v1/issues/"+world.issue, "private-notes.md", "# Private notes\n\nThe private passage.\n")
	onPrivate := world.comment(t, map[string]any{"body": "A remark on the private passage.",
		"anchor": map[string]any{"artifact": private.Artifact.Slug, "quote": "The private passage."}})
	onIssue := world.comment(t, map[string]any{"body": "A remark on the issue."})
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a document reserved for alice: %v", err)
	}
	setScopedDocumentVisibility(t, served.deps.Store, private.Artifact.RefKey, reserved)
	world.settle(t)

	target := commentListOf(world.issue)
	key := commentListKey{owner: world.issue, trees: true}
	readers := map[string]model.Actor{"alice": privateNodeAuthor(), "bob": privateNodeReader()}
	onIssueNames := ""
	// read reads the list as login and fails unless it answers the list read whole for login, naming
	// want for the comment on the reserved document and for the comment on the issue what every read
	// names; it answers the list the read kept. The answers kept by validator go first, so each read
	// builds: alice's second read would otherwise be her first answer's bytes, and build nothing.
	read := func(login, want, when string) *commentList {
		t.Helper()
		what := fmt.Sprintf("%s's read of %s %s", login, target, when)
		served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
		answer := commentListBody(t, listRead(t, handler, target, listReadOptions{login: login, trees: true, gzip: true}), what)
		if whole := wholeCommentList(t, served, readers[login], issueOwner(world.issue), "", true); !bytes.Equal(answer, whole) {
			t.Fatalf("%s answers other bytes than the list read whole for %s:\n\tread:  %s\n\twhole: %s",
				what, login, abbreviate(answer), abbreviate(whole))
		}
		if got := questionDocumentOf(t, answer, onPrivate, what); got != want {
			t.Fatalf("%s names %s for the comment on the reserved document, want %s", what, got, want)
		}
		got := questionDocumentOf(t, answer, onIssue, what)
		if onIssueNames == "" {
			onIssueNames = got
		}
		if got != onIssueNames || got == "absent" {
			t.Fatalf("%s names %s for the comment on the issue, want %s, as the first read named it", what, got, onIssueNames)
		}
		kept := served.commentLists.get(key)
		if kept == nil {
			t.Fatalf("%s kept no list", what)
		}
		return kept
	}
	// requireBuiltFrom fails unless after was built from before: the row of the comment on the
	// issue taken as it was, and that of the comment on the reserved document built again.
	requireBuiltFrom := func(before, after *commentList, what string) {
		t.Helper()
		if keptRowOf(after, onIssue) != keptRowOf(before, onIssue) {
			t.Fatalf("%s was not built from the list kept before it: the row of the comment on the issue was made again", what)
		}
		if keptRowOf(after, onPrivate) == keptRowOf(before, onPrivate) {
			t.Fatalf("%s answered the row of the comment on the reserved document that the read before it kept", what)
		}
	}
	first := read("alice", private.Artifact.ID, "first")
	second := read("bob", "null", "after alice's")
	requireBuiltFrom(first, second, "bob's read after alice's")
	third := read("alice", private.Artifact.ID, "after bob's")
	requireBuiltFrom(second, third, "alice's read after bob's")
	fourth := read("bob", "null", "after alice's second")
	requireBuiltFrom(third, fourth, "bob's read after alice's second")

	setScopedDocumentVisibility(t, served.deps.Store, private.Artifact.RefKey, graphstore.VisibilityProject)
	opened := read("bob", private.Artifact.ID, "once the document opened to him")
	requireBuiltFrom(fourth, opened, "bob's read once the document opened to him")
}

// freezeCommentListRows freezes every row of comment_list_marks and comment_watermarks in served's
// database: VACUUM FREEZE, again until each row's xmin precedes its table's relfrozenxid, which a
// row an older snapshot still saw would not.
func freezeCommentListRows(t *testing.T, served *server) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, "every row of comment_list_marks and comment_watermarks frozen", func() (int64, bool) {
		if _, err := served.deps.Store.Pool.Exec(ctx, `vacuum (freeze) comment_list_marks, comment_watermarks`); err != nil {
			t.Fatalf("freeze the comment lists' rows: %v", err)
		}
		var unfrozen int64
		if err := served.deps.Store.Pool.QueryRow(ctx, `
			select (select count(*) from comment_list_marks m, pg_class c
			        where c.oid = 'comment_list_marks'::regclass and age(m.xmin) <= age(c.relfrozenxid))
			     + (select count(*) from comment_watermarks w, pg_class c
			        where c.oid = 'comment_watermarks'::regclass and age(w.xmin) <= age(c.relfrozenxid))
		`).Scan(&unfrozen); err != nil {
			t.Fatalf("count the comment lists' rows not frozen: %v", err)
		}
		return unfrozen, unfrozen == 0
	})
}

// VACUUM FREEZE leaves the xmin a read of a row answers as it was: since PostgreSQL 9.4 a frozen
// row keeps the id of the transaction that wrote it, and a bit of its header says it is frozen,
// and a plain VACUUM gives a table no new storage. So a list whose marks and watermark were frozen
// between a read and the next write still finds the mark at the new watermark under the
// transaction that raised it (commentList.continuedBy), and builds from the kept list.
func TestAKeptCommentListBuildsFromItsMarksOnceTheirRowsAreFrozen(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "FROZE")
	world.comment(t, map[string]any{"body": "The first comment."})
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)
	world.comment(t, map[string]any{"body": "The second comment, <read> & kept."})
	world.settle(t)
	requireBrowserListBuilt(t, world, "after a comment was written", true)

	freezeCommentListRows(t, world.served)
	third := world.comment(t, map[string]any{"body": "The third comment."})
	world.settle(t)
	requireBrowserListBuilt(t, world, "after the rows were frozen and a comment was written", true)
	freezeCommentListRows(t, world.served)
	claimCommentDelivery(t, world.served, world.issue, third)
	world.settle(t)
	requireBrowserListBuilt(t, world, "after the rows were frozen and the newest comment was written again", true)
}

// restoredCommentList is one list a restore test takes back: where it is read, its owner, the
// column of the rows that name that owner with its type and the value it holds there, the table of
// the owner with the column of its key, and a write of a comment on it, which answers the
// comment's id.
type restoredCommentList struct {
	target     string
	owner      owner
	column     string
	columnType string
	value      string
	owners     string
	ownerKey   string
	comment    func(body string) string
}

// newRestoredCommentList starts a server with project on it and answers the server and one of its
// comment lists: an issue's, or, where document is true, a project document's.
func newRestoredCommentList(t *testing.T, project string, document bool) (*asOfThreadWorld, restoredCommentList) {
	t.Helper()
	world, _ := newAsOfThreadWorld(t, project)
	if !document {
		return world, restoredCommentList{
			target: commentListOf(world.issue), owner: issueOwner(world.issue), column: "issue_key", columnType: "text", value: world.issue,
			owners: "issues", ownerKey: "key",
			comment: func(body string) string { return world.comment(t, map[string]any{"body": body}) },
		}
	}
	id := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, asOfWrite(t, world.handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n\nThe notes.\n"}, "alice")).Artifact.ID
	return world, restoredCommentList{
		target: "/api/v1/artifacts/" + id + "/comments", owner: owner{ArtifactID: &id}, column: "artifact_id", columnType: "uuid", value: id,
		owners: "artifacts", ownerKey: "id",
		comment: func(body string) string {
			return decodeBody[model.Comment](t, asOfWrite(t, world.handler, http.MethodPost, "/api/v1/artifacts/"+id+"/comments",
				map[string]any{"body": body}, "alice")).ID
		},
	}
}

// commentListHistory is what a restore puts back of one list beside its rows and events: its
// watermark, every mark, and its owner's event sequence.
type commentListHistory struct {
	watermark int64
	marked    []string
	seqs      []int64
	lastSeq   int64
}

// readCommentListHistory is list's history as the database holds it now.
func readCommentListHistory(t *testing.T, served *server, list restoredCommentList) commentListHistory {
	t.Helper()
	var history commentListHistory
	if err := served.deps.Store.Pool.QueryRow(context.Background(), `
		select coalesce((select seq from comment_watermarks where `+list.column+` = $1), 0),
		       coalesce((select array_agg(comment_id::text order by seq) from comment_list_marks where `+list.column+` = $1), '{}'),
		       coalesce((select array_agg(seq order by seq) from comment_list_marks where `+list.column+` = $1), '{}'),
		       (select last_seq from `+list.owners+` where `+list.ownerKey+` = $1)
	`, list.value).Scan(&history.watermark, &history.marked, &history.seqs, &history.lastSeq); err != nil {
		t.Fatalf("read the history of %s: %v", list.target, err)
	}
	return history
}

// restoreCommentList takes list back to history under the running server, as a restore of a dump
// taken at history leaves it: the comments written since (gone) are deleted, comment_watermarks
// and comment_list_marks are truncated and loaded again, every mark past history's watermark left
// out and each mark history held that a later write moved put back at its value, the watermark
// stands at history's again, and each of also writes, through exec, what else the case takes back.
// It writes in one transaction with the triggers off, as a restore writes, so it raises no
// watermark and marks nothing: session_replication_role turns off the store's ordinary triggers,
// and the comment-list triggers (commentListTriggers), which fire in every session, are disabled until the
// restore's end, when it enables them again as the migration made them. The two tables truncated
// take new storage, as a restore's tables do (commentListStamp).
func restoreCommentList(t *testing.T, served *server, list restoredCommentList, history commentListHistory, gone []string,
	also ...func(exec func(statement string, args ...any))) {
	t.Helper()
	ctx := context.Background()
	tx, err := served.deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the restore of %s: %v", list.target, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string, args ...any) {
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("restore %s: %s: %v", list.target, statement, err)
		}
	}
	exec(`set local session_replication_role = replica`)
	for _, trigger := range commentListTriggers {
		exec(`alter table ` + trigger.table + ` disable trigger ` + trigger.name)
	}
	exec(`delete from comments where id = any($1::uuid[])`, gone)
	exec(`create temporary table dumped_watermarks on commit drop as select * from comment_watermarks`)
	exec(`create temporary table dumped_marks on commit drop as select * from comment_list_marks`)
	exec(`truncate comment_watermarks, comment_list_marks`)
	exec(`insert into comment_watermarks select * from dumped_watermarks`)
	exec(`insert into comment_list_marks select * from dumped_marks`)
	exec(`delete from comment_list_marks where `+list.column+` = $1 and seq > $2`, list.value, history.watermark)
	exec(`insert into comment_list_marks (`+list.column+`, comment_id, seq)
		select $1::`+list.columnType+`, h.comment_id, h.seq from unnest($2::uuid[], $3::bigint[]) as h(comment_id, seq)
		where not exists (select 1 from comment_list_marks m where m.`+list.column+` = $1::`+list.columnType+` and m.comment_id = h.comment_id)`,
		list.value, history.marked, history.seqs)
	exec(`update comment_watermarks set seq = $2 where `+list.column+` = $1`, list.value, history.watermark)
	for _, write := range also {
		write(exec)
	}
	for _, trigger := range commentListTriggers {
		exec(`alter table ` + trigger.table + ` enable always trigger ` + trigger.name)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the restore of %s: %v", list.target, err)
	}
}

// commentListTriggers are the triggers that mark and guard the comment lists (migrations
// 20261213074229 and 20261221224053), each with its table.
var commentListTriggers = []struct{ table, name string }{
	{"comments", "comments_watermark"},
	{"comment_mentions", "comment_mentions_watermark"},
	{"comment_deliveries", "comment_deliveries_watermark"},
	{"comment_watermarks", "comment_watermarks_guard"},
	{"comment_list_marks", "comment_list_marks_guard"},
	{"comments", "comments_scope_marks"},
	{"asks", "asks_scope_marks"},
	{"messages", "messages_scope_marks"},
	{"artifacts", "artifacts_scope_marks"},
	{"graph_nodes", "graph_nodes_scope_marks_insert"},
	{"graph_nodes", "graph_nodes_scope_marks_delete"},
	{"graph_nodes", "graph_nodes_scope_marks_update"},
}

// restoreEvents takes list's owner's events back to history's event sequence, as a restore does:
// the events past it are deleted and the owner's last_seq stands at it again.
func restoreEvents(list restoredCommentList, history commentListHistory) func(exec func(statement string, args ...any)) {
	return func(exec func(statement string, args ...any)) {
		exec(`delete from events where `+list.column+` = $1 and seq > $2`, list.value, history.lastSeq)
		exec(`update `+list.owners+` set last_seq = $2 where `+list.ownerKey+` = $1`, list.value, history.lastSeq)
	}
}

func requireListAsReadWhole(t *testing.T, world *asOfThreadWorld, list restoredCommentList, when string) {
	t.Helper()
	read := commentListBody(t, listRead(t, world.handler, list.target, browserListRead), "GET "+list.target+" "+when)
	if whole := wholeCommentList(t, world.served, privateNodeAuthor(), list.owner, "", true); !bytes.Equal(read, whole) {
		t.Fatalf("GET %s %s answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s",
			list.target, when, abbreviate(read), abbreviate(whole))
	}
}

// A database restored under a running server takes a list's history back, and the writes since
// raise its watermark again, up to the kept one or past it: their marks then sit at or below the
// kept watermark, where a build from the kept list does not look. The restore gave the list's
// tables new storage (commentListStamp), so the next read builds the list whole and answers what
// the database holds, on an issue's list and on a project document's.
func TestAKeptCommentListAnswersTheRestoredDatabaseOnceWritesCatchUp(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		for _, writesAfter := range []int{3, 5} {
			kind := "an issue's list"
			if document {
				kind = "a document's list"
			}
			t.Run(fmt.Sprintf("%s, %d writes after the restore", kind, writesAfter), func(t *testing.T) {
				t.Parallel()
				world, list := newRestoredCommentList(t, "RESTO", document)
				served := world.served
				list.comment("Written before the list was kept.")
				world.settle(t)
				commentListBody(t, listRead(t, world.handler, list.target, browserListRead), "GET "+list.target+" before the restore")
				history := readCommentListHistory(t, served, list)
				var gone []string
				for n := range 3 {
					gone = append(gone, list.comment(fmt.Sprintf("Written before the restore, %d.", n)))
				}
				world.settle(t)
				commentListBody(t, listRead(t, world.handler, list.target, browserListRead), "GET "+list.target+" after the writes the restore takes back")
				kept := readCommentListHistory(t, served, list).watermark

				restoreCommentList(t, served, list, history, gone)
				for n := range writesAfter {
					list.comment(fmt.Sprintf("Written after the restore, %d.", n))
				}
				world.settle(t)
				switch now := readCommentListHistory(t, served, list).watermark; {
				case writesAfter == 3 && now != kept:
					t.Fatalf("three writes after the restore raised the watermark to %d, want the %d the list was kept at, which this case is about", now, kept)
				case writesAfter == 5 && now <= kept:
					t.Fatalf("five writes after the restore raised the watermark to %d, want past the %d the list was kept at, which this case is about", now, kept)
				}
				requireListAsReadWhole(t, world, list, "after the restore")
			})
		}
	}
}

// The writes after a restore can bring both counters an issue's list validator stands on, its
// watermark and the issue's last_seq, to the values a kept answer was read at, with other
// comments. The storage the restore rewrote is hashed beside them (commentListETag), so the
// validator given before the restore is not answered 304, and the answer kept under it is not
// written: the read answers what the database holds.
func TestARestoreThatBringsACommentListsCountersBackAnswersNoValidatorOrAnswerGivenBeforeIt(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "RESTE", false)
	served := world.served
	list.comment("Written before the list was kept.")
	world.settle(t)
	commentListBody(t, listRead(t, world.handler, list.target, browserListRead), "GET "+list.target+" before the restore")
	history := readCommentListHistory(t, served, list)
	var gone []string
	for n := range 3 {
		gone = append(gone, list.comment(fmt.Sprintf("Written before the restore, %d.", n)))
	}
	world.settle(t)
	etag := listETagOf(t, listRead(t, world.handler, list.target, browserListRead), "GET "+list.target+" before the restore")
	before := readCommentListHistory(t, served, list)

	restoreCommentList(t, served, list, history, gone, restoreEvents(list, history))
	for n := range 3 {
		list.comment(fmt.Sprintf("Written after the restore, %d.", n))
	}
	world.settle(t)
	if after := readCommentListHistory(t, served, list); after.watermark != before.watermark || after.lastSeq != before.lastSeq {
		t.Fatalf("the writes after the restore brought the watermark to %d and last_seq to %d, want the %d and %d the kept answer was read at, which this case is about",
			after.watermark, after.lastSeq, before.watermark, before.lastSeq)
	}

	revalidated := listRead(t, world.handler, list.target, listReadOptions{trees: true, gzip: true, etag: etag})
	if revalidated.Code == http.StatusNotModified {
		t.Fatalf("GET %s with the validator given before the restore was answered 304 after it", list.target)
	}
	read := commentListBody(t, revalidated, "GET "+list.target+" with the validator given before the restore")
	if whole := wholeCommentList(t, served, privateNodeAuthor(), list.owner, "", true); !bytes.Equal(read, whole) {
		t.Fatalf("GET %s with the validator given before the restore answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s",
			list.target, abbreviate(read), abbreviate(whole))
	}
	requireListAsReadWhole(t, world, list, "after the restore")
}

// The /api/v2 reads of a comment list, a page of an issue's and of a document's, hash the
// watermark's stamp beside the two counters too (issueCommentsV2ETag, artifactCommentsV2ETag). So
// a restore whose writes bring both counters back to the values a page was read at is answered
// the page the database holds, not a 304 and not the page kept under the validator given before it.
func TestARestoreThatBringsACommentListsCountersBackChangesItsV2Validator(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		kind := "an issue's page"
		if document {
			kind = "a document's page"
		}
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "RESTV", document)
			served := world.served
			target := "/api/v2" + strings.TrimPrefix(list.target, "/api/v1")
			list.comment("Written before the page was read.")
			world.settle(t)
			history := readCommentListHistory(t, served, list)
			var gone []string
			for n := range 3 {
				gone = append(gone, list.comment(fmt.Sprintf("Written before the restore, %d.", n)))
			}
			world.settle(t)
			etag := listETagOf(t, listRead(t, world.handler, target, listReadOptions{}), "GET "+target+" before the restore")
			before := readCommentListHistory(t, served, list)

			restoreCommentList(t, served, list, history, gone, restoreEvents(list, history))
			for n := range 3 {
				list.comment(fmt.Sprintf("Written after the restore, %d.", n))
			}
			world.settle(t)
			if after := readCommentListHistory(t, served, list); after.watermark != before.watermark || after.lastSeq != before.lastSeq {
				t.Fatalf("the writes after the restore brought the watermark to %d and last_seq to %d, want the %d and %d the page was read at, which this case is about",
					after.watermark, after.lastSeq, before.watermark, before.lastSeq)
			}

			revalidated := listRead(t, world.handler, target, listReadOptions{etag: etag})
			if revalidated.Code != http.StatusOK {
				t.Fatalf("GET %s with the validator given before the restore: status=%d body=%s, want 200", target, revalidated.Code, revalidated.Body.String())
			}
			var listed page[struct {
				ID string `json:"id"`
			}]
			if err := json.Unmarshal(revalidated.Body.Bytes(), &listed); err != nil {
				t.Fatalf("decode GET %s: %v", target, err)
			}
			read := make([]string, len(listed.Items))
			for index, comment := range listed.Items {
				read[index] = comment.ID
			}
			var stored []string
			if err := served.deps.Store.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(id::text order by created_at, id), '{}') from comments where `+list.column+` = $1
			`, list.value).Scan(&stored); err != nil {
				t.Fatalf("read the comments of %s: %v", list.target, err)
			}
			if !slices.Equal(read, stored) {
				t.Fatalf("GET %s after the restore lists the comments %v, want the %v the database holds", target, read, stored)
			}
		})
	}
}

// plainExec runs statement on served's database outside any transaction of the test's, failing
// the test where it is refused.
func plainExec(t *testing.T, served *server, statement string, args ...any) {
	t.Helper()
	if _, err := served.deps.Store.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// execAs runs statement in a transaction of its own whose session_replication_role is role, and
// answers what refused it.
func execAs(served *server, role, statement string, args ...any) error {
	ctx := context.Background()
	tx, err := served.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('session_replication_role', $1, true)`, role); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// A kept list reads only the comments marked past its watermark, so a watermark set back, or a
// mark deleted, lowered or moved, would hide writes from it (migration 20261213074229's guards).
// Each such write in plain SQL is refused, in an ordinary session and under
// session_replication_role = replica alike, since the guards fire in every session, and the
// triggers' own writes still raise both.
func TestTheCommentListGuardsRefuseARewindADeleteAndAMove(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "GUARD", false)
	written := list.comment("A comment with a mark.")
	world.settle(t)
	before := readCommentListHistory(t, world.served, list)
	for _, role := range []string{"origin", "replica"} {
		for _, statement := range []string{
			`update comment_watermarks set seq = seq - 1 where issue_key = $1`,
			`update comment_watermarks set seq = seq where issue_key = $1`,
			`update comment_watermarks set issue_key = issue_key || '-moved', seq = seq + 1 where issue_key = $1`,
			`delete from comment_watermarks where issue_key = $1`,
			`update comment_list_marks set seq = seq - 1 where issue_key = $1`,
			`update comment_list_marks set comment_id = gen_random_uuid(), seq = seq + 1 where issue_key = $1`,
			`delete from comment_list_marks where issue_key = $1`,
		} {
			err := execAs(world.served, role, statement, world.issue)
			// A guard refuses by raising an exception (SQLSTATE P0001); a statement refused for
			// anything else would pass this case without a guard.
			if !store.ReadSQLState(err).Is(pgerrcode.RaiseException) {
				t.Errorf("%s, session_replication_role %s: %v, want the guard's refusal", statement, role, err)
			}
		}
	}
	asOfWrite(t, world.handler, http.MethodPatch, "/api/v1/comments/"+written, map[string]any{"body": "Edited after the refused writes."}, "alice")
	world.settle(t)
	after := readCommentListHistory(t, world.served, list)
	newest := len(after.marked) - 1
	if after.watermark <= before.watermark || newest < 0 || after.marked[newest] != written || after.seqs[newest] != after.watermark {
		t.Fatalf("after an edit the watermark is %d (was %d) and the marks %v at %v, want the watermark raised and %s marked at it",
			after.watermark, before.watermark, after.marked, after.seqs, written)
	}
}

// A delete under ALTER TABLE ... DISABLE TRIGGER raises no watermark and marks nothing, as a
// restore that loads with --disable-triggers writes. Disabling the trigger writes its catalogue
// row again, which the lists' stamp reads (commentListStorageSQL), so a read after it is enabled
// again as the migration made it builds the list whole and answers without the deleted comment.
// While the trigger stays disabled, writes move nothing the stamp holds, so no storage stands then
// (commentListStamp.settle): a second delete in that state still gets the whole list, never a 304
// to the validator before it.
func TestAKeptCommentListSeesADeleteUnderADisabledTrigger(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("the trigger enabled again before the read=%t", enabled), func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "DISAB", false)
			list.comment("Kept.")
			gone := list.comment("Deleted while the trigger is off.")
			later := list.comment("Deleted later while the trigger is still off.")
			world.settle(t)
			requireListAsReadWhole(t, world, list, "before the delete")
			etag := listETagOf(t, listRead(t, world.handler, list.target, browserListRead), "GET "+list.target+" before the delete")
			plainExec(t, world.served, `alter table comments disable trigger comments_watermark`)
			plainExec(t, world.served, `delete from comments where id = $1`, gone)
			if enabled {
				plainExec(t, world.served, `alter table comments enable always trigger comments_watermark`)
			}
			revalidated := listRead(t, world.handler, list.target, listReadOptions{trees: true, gzip: true, etag: etag})
			if revalidated.Code == http.StatusNotModified {
				t.Fatalf("GET %s with the validator given before the delete was answered 304", list.target)
			}
			requireListAsReadWhole(t, world, list, "after the delete")
			if enabled {
				return
			}
			etag = listETagOf(t, revalidated, "GET "+list.target+" while the trigger is disabled")
			plainExec(t, world.served, `delete from comments where id = $1`, later)
			if again := listRead(t, world.handler, list.target, listReadOptions{trees: true, gzip: true, etag: etag}); again.Code == http.StatusNotModified {
				t.Fatalf("GET %s with the validator given while the trigger was disabled was answered 304 after another delete", list.target)
			}
			requireListAsReadWhole(t, world, list, "after another delete while the trigger is disabled")
		})
	}
}

// A trigger the lists' stamp expects that is missing, or that fires in ordinary sessions only as a
// data-only restore with --disable-triggers leaves it (ENABLE TRIGGER ALL), leaves the stamp no
// storage, and writes may then move no watermark (commentListStamp.settle): every read builds the
// list whole, under a validator no other read is given, and neither the list nor its answer is
// kept for a read that could not take them. In each state a comment is then deleted and another
// edited under session_replication_role = replica, which the second state's trigger passes, and
// the read after them answers the database's rows.
func TestACommentListWithATriggerMissingOrNotAlwaysOnBuildsEveryReadWhole(t *testing.T) {
	t.Parallel()
	for _, state := range []struct{ name, statement string }{
		{"a trigger missing", `drop trigger comment_list_marks_guard on comment_list_marks`},
		{"a trigger firing in ordinary sessions only", `alter table comments enable trigger comments_watermark`},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "NOTRG", false)
			list.comment("A comment.")
			gone := list.comment("Deleted under the replica role.")
			edited := list.comment("Edited under the replica role.")
			world.settle(t)
			plainExec(t, world.served, state.statement)
			etag := listETagOf(t, listRead(t, world.handler, list.target, browserListRead), "GET "+list.target+" in that state")
			if err := execAs(world.served, "replica", `delete from comments where id = $1`, gone); err != nil {
				t.Fatalf("delete a comment under the replica role: %v", err)
			}
			if err := execAs(world.served, "replica", `update comments set body = 'Changed under the replica role.' where id = $1`, edited); err != nil {
				t.Fatalf("edit a comment under the replica role: %v", err)
			}
			again := listRead(t, world.handler, list.target, listReadOptions{trees: true, gzip: true, etag: etag})
			if again.Code != http.StatusOK {
				t.Fatalf("GET %s with the validator just given: status=%d, want 200 in that state", list.target, again.Code)
			}
			if next := listETagOf(t, again, "GET "+list.target+" again"); next == etag {
				t.Fatalf("GET %s gave the validator %s twice in that state", list.target, etag)
			}
			requireListAsReadWhole(t, world, list, "in that state")
			// A plain read's answer is kept under its key whatever its size (writeKeptListAnswer).
			commentListBody(t, listRead(t, world.handler, list.target, listReadOptions{trees: true}), "GET "+list.target+" plain")
			if world.served.commentLists.get(commentListKey{owner: list.value, trees: true}) != nil {
				t.Fatalf("the server kept the list of %s, read in that state", list.target)
			}
			if held := world.served.listAnswers.Held(); held != 0 {
				t.Fatalf("the server kept %d bytes of list answers read in that state", held)
			}
		})
	}
}

// The marking triggers and the guards fire under session_replication_role = replica too, on tables
// whose storage stays as it was. In the first sequence, three comments are deleted there, then their
// marks' delete and a rewind of the watermark are refused, and five comments are posted through the
// server; in the second, a delete and an edit there are the only writes. Each read after them builds
// from the kept list and answers the rows the database holds.
func TestAKeptCommentListSeesWritesUnderTheReplicaRole(t *testing.T) {
	t.Parallel()
	for _, sequence := range []struct {
		name string
		// alone is the second sequence: a delete and an edit are the only writes.
		alone bool
	}{{"deletes, a refused rewind, then posts", false}, {"a delete and an edit alone", true}} {
		t.Run(sequence.name, func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "REPLI", false)
			list.comment("Kept.")
			before := readCommentListHistory(t, world.served, list).watermark
			var written []string
			for n := range 3 {
				written = append(written, list.comment(fmt.Sprintf("Written before the replica-role writes, %d.", n)))
			}
			world.settle(t)
			requireBrowserListBuilt(t, world, "before the replica-role writes", false)
			replica := func(what, statement string, args ...any) error {
				err := execAs(world.served, "replica", statement, args...)
				if err != nil && !store.ReadSQLState(err).Is(pgerrcode.RaiseException) {
					t.Fatalf("%s under the replica role: %v", what, err)
				}
				return err
			}
			if sequence.alone {
				if replica("delete a comment", `delete from comments where id = $1`, written[0]) != nil ||
					replica("edit a comment", `update comments set body = 'Changed under the replica role.' where id = $1`, written[1]) != nil {
					t.Fatal("a delete or an edit of a comment under the replica role was refused")
				}
				requireBrowserListBuilt(t, world, "after a delete and an edit under the replica role", true)
				return
			}
			if replica("delete three comments", `delete from comments where id = any($1::uuid[])`, written) != nil {
				t.Fatal("the delete of three comments under the replica role was refused")
			}
			if replica("delete their marks", `delete from comment_list_marks where issue_key = $1 and comment_id = any($2::uuid[])`, world.issue, written) == nil {
				t.Error("the delete of the deleted comments' marks under the replica role went through, want the guard's refusal")
			}
			if replica("set the watermark back", `update comment_watermarks set seq = $2 where issue_key = $1`, world.issue, before) == nil {
				t.Error("the watermark set back under the replica role went through, want the guard's refusal")
			}
			for n := range 5 {
				list.comment(fmt.Sprintf("Posted after the replica-role writes, %d.", n))
			}
			world.settle(t)
			requireBrowserListBuilt(t, world, "after the replica-role writes and five posts", true)
		})
	}
}

// continuedBy takes a reading as the kept list's history only under the same epoch and storage,
// at the kept watermark raised by the same transaction, or past it where the raise to the new
// watermark marked a comment. It refuses a raise that marked nothing, such as a hand-written
// UPDATE of the watermark.
func TestACommentListContinuesOnlyThroughARaiseThatMarked(t *testing.T) {
	t.Parallel()
	kept := newCommentList(commentListStamp{watermark: 5, raisedBy: 100, epoch: 1, storage: "s"}, time.Time{}, nil, nil)
	marked := []commentListMark{{comment: [16]byte{1}, seq: 6, xmin: 200}}
	for _, reading := range []struct {
		name   string
		now    commentListStamp
		marked []commentListMark
		want   bool
	}{
		{"the same watermark raised by the same transaction", commentListStamp{watermark: 5, raisedBy: 100, epoch: 1, storage: "s"}, nil, true},
		{"the same watermark raised by another transaction", commentListStamp{watermark: 5, raisedBy: 101, epoch: 1, storage: "s"}, nil, false},
		{"a raise that marked a comment at the new watermark", commentListStamp{watermark: 6, raisedBy: 200, epoch: 1, storage: "s"}, marked, true},
		{"a raise that marked nothing", commentListStamp{watermark: 6, raisedBy: 200, epoch: 1, storage: "s"}, nil, false},
		{"a raise whose mark is another transaction's", commentListStamp{watermark: 6, raisedBy: 201, epoch: 1, storage: "s"}, marked, false},
		{"a watermark set back", commentListStamp{watermark: 4, raisedBy: 100, epoch: 1, storage: "s"}, nil, false},
		{"another epoch", commentListStamp{watermark: 6, raisedBy: 200, epoch: 2, storage: "s"}, marked, false},
		{"another storage", commentListStamp{watermark: 6, raisedBy: 200, epoch: 1, storage: "t"}, marked, false},
	} {
		if got := kept.continuedBy(reading.now, reading.marked); got != reading.want {
			t.Errorf("%s: continuedBy answers %t, want %t", reading.name, got, reading.want)
		}
	}
}

// A restore can leave a list's watermark below marks that stay, here by emptying
// comment_watermarks as a data-only restore of that table alone does. A write of the comment
// marked highest, straight after, must still go through: its raise passes every mark of the list
// (comment_list_mark), so the guard that keeps a mark from going down never refuses it. The write
// is made three ways - in SQL, through the API, and as a delivery attempt's mention - each straight
// after a watermark emptied again, so each meets a watermark below the mark it moves, and the read
// builds the list whole and answers them.
func TestACommentWrittenAgainAfterItsWatermarkFellBelowItsMarkGoesThrough(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		t.Run(fmt.Sprintf("document=%t", document), func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "BELOW", document)
			for range 3 {
				list.comment("Marked below the newest comment.")
			}
			highest := list.comment("Marked highest before the watermark fell.")
			world.settle(t)
			requireListAsReadWhole(t, world, list, "before the watermark fell")
			for _, write := range []struct {
				name string
				run  func() error
			}{
				{"an SQL edit", func() error {
					_, err := world.served.deps.Store.Pool.Exec(context.Background(),
						`update comments set body = 'Edited in SQL once the watermark fell below its mark.' where id = $1`, highest)
					return err
				}},
				{"a PATCH", func() error {
					edited := asOfWrite(t, world.handler, http.MethodPatch, "/api/v1/comments/"+highest,
						map[string]any{"body": "Edited through the API once the watermark fell below its mark."}, "alice")
					if edited.Code != http.StatusOK {
						return fmt.Errorf("status=%d body=%s", edited.Code, edited.Body.String())
					}
					return nil
				}},
				{"a mention", func() error {
					_, err := world.served.deps.Store.Pool.Exec(context.Background(), `insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
						values ($1, 'session:s1', 'steer', 's1')`, highest)
					return err
				}},
			} {
				before := readCommentListHistory(t, world.served, list)
				if before.marked[len(before.marked)-1] != highest {
					t.Fatalf("before %s the comment marked highest is %s, want %s, which this case is about", write.name, before.marked[len(before.marked)-1], highest)
				}
				plainExec(t, world.served, `truncate comment_watermarks`)
				if fell := readCommentListHistory(t, world.served, list); fell.watermark >= fell.seqs[len(fell.seqs)-1] {
					t.Fatalf("before %s the watermark stands at %d, not below the highest mark %d, which this case is about", write.name, fell.watermark, fell.seqs[len(fell.seqs)-1])
				}
				if err := write.run(); err != nil {
					t.Errorf("%s of the comment marked highest, once the watermark fell below its mark: %v", write.name, err)
					continue
				}
				world.settle(t)
				if after := readCommentListHistory(t, world.served, list); after.seqs[len(after.seqs)-1] != after.watermark || after.watermark <= before.seqs[len(before.seqs)-1] {
					t.Fatalf("after %s the newest mark stands at %d and the watermark at %d, want the watermark raised past the earlier highest mark %d to the newest mark",
						write.name, after.seqs[len(after.seqs)-1], after.watermark, before.seqs[len(before.seqs)-1])
				}
				requireListAsReadWhole(t, world, list, "after "+write.name)
			}
		})
	}
}

// A data-only restore loads its rows with search_path empty (pg_dump's set_config), so the
// triggers its writes fire resolve no name that is not qualified. A mention written that way
// still raises its list and marks its comment.
func TestTheMarkingTriggersRunWithAnEmptySearchPath(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "EMPTY", false)
	written := list.comment("Its mention is written with no search path.")
	world.settle(t)
	before := readCommentListHistory(t, world.served, list).watermark
	ctx := context.Background()
	tx, err := world.served.deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select pg_catalog.set_config('search_path', '', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, 'session:s1', 'steer', 's1')`, written); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit a mention written with an empty search path: %v", err)
	}
	if after := readCommentListHistory(t, world.served, list); after.watermark <= before || after.marked[len(after.marked)-1] != written {
		t.Fatalf("after the mention the watermark is %d (was %d) and the newest mark %v, want it raised and %s marked", after.watermark, before, after.marked, written)
	}
}

// readOwnerCommentsAmong reads the comments whose ids it is given and no other, so an empty or nil
// set reads none, not the owner's whole list.
func TestReadOwnerCommentsAmongEmptyIDsReadsNoCommentList(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "AMONG", false)
	list.comment("Not selected by any set.")
	id := list.comment("Selected by its own id.")
	world.settle(t)
	for _, ids := range [][]string{nil, {}, {id}} {
		comments, err := readOwnerCommentsAmong(t.Context(), world.served.deps.Store.Pool, list.owner, "", ids)
		if err != nil {
			t.Fatal(err)
		}
		read := make([]string, len(comments))
		for index, comment := range comments {
			read[index] = comment.ID
		}
		if !slices.Equal(read, ids) {
			t.Errorf("read among %v returned the comments %v, want those ids alone", ids, read)
		}
	}
}

func TestACommentListCacheKeyOwnsItsStrings(t *testing.T) {
	t.Parallel()
	request := strings.Repeat("x", 1<<20)
	key := commentListKey{owner: request[10:20], filter: request[30:40]}
	kept := newCommentList(commentListStamp{}, time.Time{}, nil, nil)
	cache := newCommentListCache(1 << 20)
	cache.put(key, kept)
	entry := cache.order.Front().Value.(*commentListEntry)
	for name, stored := range map[string]string{"owner": entry.key.owner, "filter": entry.key.filter} {
		original := key.owner
		if name == "filter" {
			original = key.filter
		}
		if unsafe.StringData(stored) == unsafe.StringData(original) {
			t.Errorf("the kept key's %s pins the request's 1 MiB string", name)
		}
	}
	for stored := range cache.items {
		if unsafe.StringData(stored.owner) == unsafe.StringData(key.owner) ||
			unsafe.StringData(stored.filter) == unsafe.StringData(key.filter) {
			t.Error("the map's key pins the request's 1 MiB string")
		}
	}
	if held, _, _ := commentListCacheHolds(cache); held != kept.charge+20+commentListEntryBytes {
		t.Errorf("the empty list is charged %d bytes, want %d", held, kept.charge+20+commentListEntryBytes)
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

	first := newCommentList(commentListStamp{watermark: 1}, start, rows, nil)
	if len(first.pieces) < 3 {
		t.Fatalf("%d rows of %d bytes were compressed in %d pieces; this case needs several", len(rows), first.size, len(first.pieces))
	}
	requireInflates(first, "the first build")

	changed := append([]*commentListRow(nil), rows...)
	changed[len(rows)/2] = row(len(rows)/2, "a rewritten comment ")
	for index := len(rows); index < len(rows)+5; index++ {
		changed = append(changed, row(index, words))
	}
	next := newCommentList(commentListStamp{watermark: 2}, start, changed, first.pieces)
	requireInflates(next, "a build after a row was rewritten and rows were added")
	if &next.pieces[0].deflated[0] != &first.pieces[0].deflated[0] {
		t.Error("the first piece, which the change left alone, was compressed again")
	}

	empty := newCommentList(commentListStamp{watermark: 3}, start, nil, nil)
	if got := string(empty.plain()); got != "[]\n" || empty.size != len(got) {
		t.Fatalf("the empty list answers %q (size %d), want %q", got, empty.size, "[]\n")
	}
}

// A kept comment list is charged what keeping it costs: a cost for its entry, the bytes of its
// key's strings and the whole arrays its rows and pieces hold, not the part of them its JSON
// fills. The ?artifact= scope in the key is text a caller chooses, and a scope no comment is
// anchored in answers the empty list, so a caller asking for one made-up scope after another keeps
// an empty list under each: each is charged its entry and its key, the oldest leave, and the lists
// kept stay a bounded number. Charged only the JSON its rows and pieces fill, each empty list would
// cost nothing and none would leave, until the map of keys filled the process.
func TestAKeptCommentListIsChargedItsEntryItsKeyAndTheArraysItHolds(t *testing.T) {
	t.Parallel()
	const limit = 1 << 20
	cache := newCommentListCache(limit)

	encoded := append(make([]byte, 0, 64<<10), `{"id":"00000000-0000-0000-0000-000000000001"}`...)
	row := &commentListRow{id: "00000000-0000-0000-0000-000000000001", encoded: encoded}
	kept := newCommentList(commentListStamp{watermark: 1}, time.Time{}, []*commentListRow{row}, nil)
	key := commentListKey{owner: "KEPT-1", filter: strings.Repeat("f", 8<<10)}
	cache.put(key, kept)
	least := int64(cap(row.encoded) + cap(kept.pieces[0].deflated) + len(key.owner) + len(key.filter))
	if held, _, _ := commentListCacheHolds(cache); held < least {
		t.Fatalf("a list of one row, its %d bytes of JSON in an array of %d, under a key of %d bytes is charged %d bytes, less than the %d its arrays and its key hold",
			len(row.encoded), cap(row.encoded), len(key.owner)+len(key.filter), held, least)
	}

	// An entry costs the map's slot, the order's element, the entry and the list, which come to
	// more than 256 bytes on a 64-bit build, so a bound of 1 MiB holds fewer than 4,096 of them.
	const most = limit / 256
	empty := newCommentList(commentListStamp{}, time.Time{}, nil, nil)
	for index := range 10_000 {
		cache.put(commentListKey{owner: key.owner, filter: fmt.Sprintf("made-up-%d", index)}, empty)
		held, lists, evicted := commentListCacheHolds(cache)
		switch {
		case held > limit:
			t.Fatalf("after %d empty lists the cache is charged %d, over its %d bound", index+1, held, limit)
		case lists > most:
			t.Fatalf("after %d empty lists the cache keeps %d of them, more than the %d its bound holds", index+1, lists, most)
		case evicted > 0 && 2*evicted >= lists:
			t.Fatalf("after %d empty lists the cache's map holds the slots of %d dropped lists beside %d kept ones, want it made afresh once the dropped are half the kept",
				index+1, evicted, lists)
		}
	}
	if cache.get(key) != nil {
		t.Error("the first list was kept though the empty lists that followed it passed the cache's whole bound")
	}
}
