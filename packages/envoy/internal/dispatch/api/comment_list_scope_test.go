package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type listReadStatements struct {
	mu   sync.Mutex
	sent []listReadStatement
}

type listReadStatement struct {
	sql  string
	args []any
}

func (r *listReadStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) != nil {
		r.mu.Lock()
		r.sent = append(r.sent, listReadStatement{sql: data.SQL, args: slices.Clone(data.Args)})
		r.mu.Unlock()
	}
	return ctx
}

func (r *listReadStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *listReadStatements) take() []listReadStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

type listReadNode struct {
	NodeType         string         `json:"Node Type"`
	Schema           string         `json:"Schema"`
	RelationName     string         `json:"Relation Name"`
	Rows             float64        `json:"Actual Rows"`
	Loops            float64        `json:"Actual Loops"`
	RemovedByFilter  float64        `json:"Rows Removed by Filter"`
	RemovedByRecheck float64        `json:"Rows Removed by Index Recheck"`
	Hit              int64          `json:"Shared Hit Blocks"`
	Read             int64          `json:"Shared Read Blocks"`
	Plans            []listReadNode `json:"Plans"`
}

func (node listReadNode) rowsExamined() float64 {
	rows := 0.0
	if node.RelationName != "" && strings.HasSuffix(node.NodeType, " Scan") &&
		node.Schema != "pg_catalog" && node.Schema != "information_schema" && node.Schema != "pg_toast" {
		rows = (node.Rows + node.RemovedByFilter + node.RemovedByRecheck) * node.Loops
	}
	for _, child := range node.Plans {
		rows += child.rowsExamined()
	}
	return rows
}

type listReadCost struct {
	buffers int64
	rows    float64
}

func readBuffers(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sent []listReadStatement) int64 {
	t.Helper()
	return readListWork(t, pool, sent, false).buffers
}

func readListWork(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sent []listReadStatement, examineRows bool) listReadCost {
	t.Helper()
	explain := "explain (analyze, buffers, format json) "
	if examineRows {
		explain = "explain (analyze, buffers, verbose, format json) "
	}
	var cost listReadCost
	reads := 0
	for _, statement := range sent {
		head := strings.ToLower(strings.TrimSpace(statement.sql))
		if !strings.HasPrefix(head, "select") && !strings.HasPrefix(head, "with") {
			continue
		}
		reads++
		var planJSON []byte
		if err := pool.QueryRow(context.Background(), explain+statement.sql, statement.args...).Scan(&planJSON); err != nil {
			t.Fatalf("explain %s: %v", statement.sql, err)
		}
		var plans []struct {
			Plan listReadNode `json:"Plan"`
		}
		if err := json.Unmarshal(planJSON, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("decode the plan of %s: %v (%s)", statement.sql, err, planJSON)
		}
		cost.buffers += plans[0].Plan.Hit + plans[0].Plan.Read
		if examineRows {
			cost.rows += plans[0].Plan.rowsExamined()
		}
	}
	if reads == 0 {
		t.Fatalf("the read sent no statement that reads (%d sent), so nothing of it was counted", len(sent))
	}
	return cost
}

type longCommentList struct {
	recorder *listReadStatements
	handler  http.Handler
	database *store.Store
	served   *server
	world    *asOfThreadWorld
	notes    string
	target   string
	held     int
}

func newLongCommentList(t *testing.T, key string) *longCommentList {
	t.Helper()
	list := &longCommentList{recorder: &listReadStatements{}}
	list.handler, list.database, _, list.served = newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t), tracer: list.recorder})
	asOfWrite(t, list.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "Comment list costs"}, "alice")
	list.world = &asOfThreadWorld{handler: list.handler, served: list.served}
	list.world.issue = asOfIssue(t, list.handler, map[string]any{"project": key, "title": "A long comment list"}).Key
	list.notes = uploadDocument(t, list.handler, "/api/v1/issues/"+list.world.issue, "notes.md", "# Notes\n\nA passage.\n").Artifact.ID
	list.target = commentListOf(list.world.issue)
	return list
}

func (list *longCommentList) grow(t *testing.T, n int) {
	t.Helper()
	ctx := context.Background()
	third := (n - list.held) / 3
	if _, err := list.database.Pool.Exec(ctx, `
		with roots as (
			insert into comments (issue_key, author, body, created_at)
			select $1, '{"kind":"user","id":"alice"}', 'Root ' || ($3 + g), now() - ((10000 - $3 - g) || ' seconds')::interval
			from generate_series(1, $2) g
			returning id, created_at
		), replies as (
			insert into comments (issue_key, author, body, reply_to, created_at)
			select $1, '{"kind":"user","id":"alice"}', 'A reply.', id, created_at + interval '1 millisecond' from roots
			returning id
		)
		insert into comments (issue_key, author, body, anchor, created_at)
		select $1, '{"kind":"user","id":"alice"}', 'Anchored ' || ($3 + g),
		       jsonb_build_object('artifact_id', $4::text, 'quote', 'A passage.'), now() - ((10000 - $3 - g) || ' seconds')::interval
		from generate_series(1, $2) g`, list.world.issue, third, list.held, list.notes); err != nil {
		t.Fatalf("write %d comments more: %v", 3*third, err)
	}
	if _, err := list.database.Pool.Exec(ctx, `analyze comments; analyze comment_list_marks`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	list.held += 3 * third
	list.world.settle(t)
}

// A comment list's validator and the update of a kept list read as much of the database for a list
// eight times as long. The validator reads the list's watermark alone, which every write a
// comment's document is decided from raises (20261221224053_comment_list_scope_marks), and no
// comment; the update reads the comments marked since the kept list and nothing of the others. So a
// 304 and a read after one comment is posted each touch the same buffers, give or take a page of an
// index grown deeper, whether the issue holds 60 comments or 480: what a reader polling a large issue
// pays does not grow with it. Each read is counted on the statements it sends, each run again under
// EXPLAIN (readListWork), so the count does not hang on the machine's load. A connection that first
// runs the list's stamp reads some 130 catalogue pages more for the names in it, so each statement
// counts at its second run on one connection. The rows examined are held as well: a read of every
// comment of a compact list fits in the buffers allowed.
func TestACommentListsValidatorAndKeptUpdateReadAsMuchOfALongList(t *testing.T) {
	t.Parallel()
	list := newLongCommentList(t, "COSTL")
	target := list.target
	type cost struct{ conditional, update listReadCost }
	work := func() listReadCost {
		t.Helper()
		sent := list.recorder.take()
		connection, err := list.database.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatalf("take a connection to explain the read on: %v", err)
		}
		defer connection.Release()
		readListWork(t, connection, sent, true)
		return readListWork(t, connection, sent, true)
	}
	measure := func(n int) cost {
		t.Helper()
		list.grow(t, n)
		etag := listETagOf(t, listRead(t, list.handler, target, browserListRead), fmt.Sprintf("GET %s of %d comments", target, list.held))
		list.recorder.take()
		conditional := listRead(t, list.handler, target, listReadOptions{trees: true, gzip: true, etag: etag, counted: true})
		if conditional.Code != http.StatusNotModified {
			t.Fatalf("GET %s of %d comments with the validator just given: status=%d, want 304", target, list.held, conditional.Code)
		}
		var measured cost
		measured.conditional = work()
		list.world.comment(t, map[string]any{"body": "One more."})
		list.held++
		list.world.settle(t)
		updated := listRead(t, list.handler, target, listReadOptions{trees: true, gzip: true, etag: etag, counted: true})
		if updated.Code != http.StatusOK {
			t.Fatalf("GET %s of %d comments after one more: status=%d, want 200", target, list.held, updated.Code)
		}
		if list.served.commentLists.get(commentListKey{owner: list.world.issue, trees: true}) == nil {
			t.Fatalf("GET %s of %d comments kept no list, so no update was measured", target, list.held)
		}
		measured.update = work()
		return measured
	}
	short, long := measure(60), measure(480)
	const slack = 64
	if long.conditional.buffers > short.conditional.buffers+slack {
		t.Errorf("a 304 reads %d buffers of a list of %d comments and %d of one of about 60: the validator reads the comments", long.conditional.buffers, list.held, short.conditional.buffers)
	}
	if long.update.buffers > short.update.buffers+slack {
		t.Errorf("an update after one comment reads %d buffers of a list of %d comments and %d of one of about 60: the update reads comments no mark names", long.update.buffers, list.held, short.update.buffers)
	}
	if long.conditional.rows > short.conditional.rows+slack {
		t.Errorf("a 304 examines %.0f rows of a list of %d comments and %.0f of one of about 60: the validator reads the comments",
			long.conditional.rows, list.held, short.conditional.rows)
	}
	if long.update.rows > short.update.rows+slack {
		t.Errorf("an update after one comment examines %.0f rows of a list of %d comments and %.0f of one of about 60: the update reads comments no mark names",
			long.update.rows, list.held, short.update.rows)
	}
	t.Logf("rows examined: 304 %.0f (about 60 comments) and %.0f (%d); update %.0f and %.0f",
		short.conditional.rows, long.conditional.rows, list.held, short.update.rows, long.update.rows)
	t.Logf("buffers: 304 %d (about 60 comments) and %d (%d); update %d and %d",
		short.conditional.buffers, long.conditional.buffers, list.held, short.update.buffers, long.update.buffers)
}

// A whole build of a comment list - a read with no list kept, the first after a server starts and
// the first after the cache drops the list - reads little more of the database for each comment
// it adds: the pages of the comments and of their side tables, and no read of its own for each
// comment's documents. Those are read for the whole list in one pass over the rows the build
// already holds (refs.CommentScopes): each ask and each issue spec once, each comment a listed
// comment's walk passes read only where the list does not hold it, and no reader's predicate where
// the store reserves no node a scope reads. A walk of each comment's chain, read once per comment,
// read about 23 buffers for each. Each build is counted on the statements it sends, each run again
// under EXPLAIN (readBuffers).
func TestACommentListsWholeBuildReadsLittleMoreForEachComment(t *testing.T) {
	t.Parallel()
	list := newLongCommentList(t, "COSTB")
	build := func(n int) int64 {
		t.Helper()
		list.grow(t, n)
		list.served.commentLists = newCommentListCache(commentListCacheBytes)
		list.served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
		list.recorder.take()
		what := fmt.Sprintf("GET %s of %d comments with no list kept", list.target, list.held)
		built := listRead(t, list.handler, list.target, listReadOptions{trees: true, gzip: true, counted: true})
		buffers := readBuffers(t, list.database.Pool, list.recorder.take())
		var rows []struct {
			ID               string  `json:"id"`
			Body             string  `json:"body"`
			ReplyTo          *string `json:"reply_to"`
			QuestionDocument *string `json:"question_document"`
		}
		if err := json.Unmarshal(commentListBody(t, built, what), &rows); err != nil {
			t.Fatalf("%s: decode the list: %v", what, err)
		}
		if len(rows) != list.held {
			t.Fatalf("%s answers %d comments", what, len(rows))
		}
		named := make(map[string]*string, len(rows))
		for _, row := range rows {
			named[row.ID] = row.QuestionDocument
		}
		for _, row := range rows {
			if strings.HasPrefix(row.Body, "Anchored") && (row.QuestionDocument == nil || *row.QuestionDocument != list.notes) {
				t.Fatalf("%s names %v for the anchored comment %s, want the notes %s", what, row.QuestionDocument, row.ID, list.notes)
			}
			if row.ReplyTo != nil && !reflect.DeepEqual(row.QuestionDocument, named[*row.ReplyTo]) {
				t.Fatalf("%s names %v for the reply %s and %v for its root %s", what, row.QuestionDocument, row.ID, named[*row.ReplyTo], *row.ReplyTo)
			}
		}
		return buffers
	}
	short := build(60)
	shortHeld := list.held
	long := build(480)
	const commentsPerBuffer = 4
	added := list.held - shortHeld
	if long-short > int64(added/commentsPerBuffer) {
		t.Errorf("a whole build reads %d buffers of a list of %d comments and %d of one of %d: %.1f for each of the %d comments added, where it may read one for every %d",
			long, list.held, short, shortHeld, float64(long-short)/float64(added), added, commentsPerBuffer)
	}
	t.Logf("buffers: whole build %d (%d comments) and %d (%d)", short, shortHeld, long, list.held)
}

func replyBlockDocumentOf(t *testing.T, answer []byte, id, what string) string {
	t.Helper()
	var rows []struct {
		ID         string                     `json:"id"`
		ReplyBlock map[string]json.RawMessage `json:"reply_block"`
	}
	if err := json.Unmarshal(answer, &rows); err != nil {
		t.Fatalf("%s: decode: %v", what, err)
	}
	for _, row := range rows {
		if row.ID != id {
			continue
		}
		if row.ReplyBlock == nil {
			return "no block"
		}
		member, held := row.ReplyBlock["question_document"]
		if !held {
			return "absent"
		}
		return string(member)
	}
	t.Fatalf("%s holds no row of comment %s", what, id)
	return ""
}

// A reply quoting a block of a comment anchored to a document reserved for alice names that
// document in its block for alice and none for bob, each read built from the list kept by the read
// before it as production keeps it: the list warmed as every reader, then alice, bob, alice, bob,
// bob and alice, each sending the other's validator, which no read answers 304. Each read answers
// the list read whole for its reader. Then the document opens to bob, a write of a visibility that
// marks the comments that name it, and bob's old validator gets a 200 whose reply's block names it.
func TestAKeptCommentListAnswersEachReaderTheDocumentOfTheBlockAReplyQuotes(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "KEPTB")
	handler, served := world.handler, world.served
	private := uploadDocument(t, handler, "/api/v1/issues/"+world.issue, "private-notes.md", "# Private notes\n\nThe private passage.\n")
	parent := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.",
		"anchor": map[string]any{"artifact": private.Artifact.Slug, "quote": "The private passage."}})
	reply := world.comment(t, map[string]any{"body": "On beta, written on the issue.", "reply_to_block": "b2", "reply_to": parent})
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a document reserved for alice: %v", err)
	}
	setScopedDocumentVisibility(t, served.deps.System, private.Artifact.RefKey, reserved)
	world.settle(t)
	target := commentListOf(world.issue)
	readers := map[string]model.Actor{"alice": privateNodeAuthor(), "bob": privateNodeReader()}
	quoted := map[string]string{"alice": `"` + private.Artifact.ID + `"`, "bob": "null"}

	everybody := served.commentListWarmReader(served.lifetime)
	basis, err := served.readCommentListBasis(everybody, issueOwner(world.issue))
	if err != nil {
		t.Fatalf("read the list's basis: %v", err)
	}
	if _, err := served.commentListAnswer(everybody, everyReader, issueOwner(world.issue), "", world.issue, true, basis); err != nil {
		t.Fatalf("warm the list as every reader: %v", err)
	}
	if served.commentLists.get(commentListKey{owner: world.issue, trees: true}) == nil {
		t.Fatal("the warmed list is not the one that everybody shares")
	}
	etags := map[string]string{}
	for index, login := range []string{"alice", "bob", "alice", "bob", "bob", "alice"} {
		what := fmt.Sprintf("%s's read %d of %s", login, index+1, target)
		other := map[string]string{"alice": "bob", "bob": "alice"}[login]
		response := listRead(t, handler, target, listReadOptions{login: login, trees: true, gzip: true, etag: etags[other]})
		if response.Code == http.StatusNotModified {
			t.Fatalf("%s with %s's validator was answered 304", what, other)
		}
		etags[login] = response.Header().Get("ETag")
		answer := commentListBody(t, response, what)
		if whole := wholeCommentList(t, served, readers[login], issueOwner(world.issue), "", true); !bytes.Equal(answer, whole) {
			t.Fatalf("%s answers other bytes than the list read whole for %s:\n\tread:  %s\n\twhole: %s", what, login, abbreviate(answer), abbreviate(whole))
		}
		if got := replyBlockDocumentOf(t, answer, reply, what); got != quoted[login] {
			t.Fatalf("%s: the reply's block names %s, want %s", what, got, quoted[login])
		}
	}
	setScopedDocumentVisibility(t, served.deps.System, private.Artifact.RefKey, graphstore.VisibilityProject)
	response := listRead(t, handler, target, listReadOptions{login: "bob", trees: true, gzip: true, etag: etags["bob"]})
	if response.Code == http.StatusNotModified {
		t.Fatal("bob's read once the document opened to him was answered 304 on his old validator")
	}
	answer := commentListBody(t, response, "bob's read once the document opened to him")
	if got := replyBlockDocumentOf(t, answer, reply, "bob's read once the document opened to him"); got != `"`+private.Artifact.ID+`"` {
		t.Fatalf("bob's read once the document opened to him: the reply's block names %s, want the document", got)
	}
}
<<<<<<< 05a4f6ee

func TestARequestWriterInvalidatesAKeptCommentListWhoseDependentsAreHidden(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "SCOPER")
	handler, served := world.handler, world.served
	first := uploadDocument(t, handler, "/api/v1/issues/"+world.issue, "first.md", "# First\n\nThe first passage.\n")
	second := uploadDocument(t, handler, "/api/v1/issues/"+world.issue, "second.md", "# Second\n\nThe second passage.\n")
	root := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.",
		"anchor": map[string]any{"artifact": first.Artifact.Slug, "quote": "The first passage."}})
	reply := world.comment(t, map[string]any{"body": "On beta.", "reply_to": root, "reply_to_block": "b2"})
	unrelated := world.comment(t, map[string]any{"body": "An unchanged anchored comment.",
		"anchor": map[string]any{"artifact": first.Artifact.Slug, "quote": "The first passage."}})
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor()))
	if err != nil {
		t.Fatal(err)
	}
	setScopedNodeVisibility(t, served.deps.System, graphstore.KindComment, reply, privateNodeAuthor(), reserved)
	world.settle(t)
	target := commentListOf(world.issue)
	warmed := listRead(t, handler, target, browserListRead)
	etag := listETagOf(t, warmed, "alice's list before the anchor changed")
	beforeBody := commentListBody(t, warmed, "alice's list before the anchor changed")
	if got := questionDocumentOf(t, beforeBody, root, "alice's list before the anchor changed"); got != first.Artifact.ID {
		t.Fatalf("the root names %s before the write, want %s", got, first.Artifact.ID)
	}
	key := commentListKey{owner: world.issue, trees: true, sight: commentListSight(t, served, "alice")}
	before := served.commentLists.get(key)
	if before == nil || keptRowOf(before, root) == nil || keptRowOf(before, reply) == nil || keptRowOf(before, unrelated) == nil {
		t.Fatal("alice's read kept no complete comment list")
	}
	viewer := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"SCOPER"}, Person: "bob", Open: true})
	err = pgx.BeginFunc(viewer, served.deps.Store.Pool, func(tx pgx.Tx) error {
		var role string
		var hidden int
		if err := tx.QueryRow(viewer, `select current_user::text,
			(select count(*) from comments where id = $1::uuid)`, reply).Scan(&role, &hidden); err != nil {
			return err
		}
		if role != store.RequestRole || hidden != 0 {
			return fmt.Errorf("writer role=%s reads %d dependent comments, want dispatch_app and zero", role, hidden)
		}
		written, err := tx.Exec(viewer, `update comments
			set anchor = jsonb_build_object('artifact_id', $2::text, 'quote', 'The second passage.')
			where id = $1::uuid`, root, second.Artifact.ID)
		if err != nil {
			return err
		}
		if written.RowsAffected() != 1 {
			return fmt.Errorf("writer changed %d root comments, want one", written.RowsAffected())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("change the anchor under the request role with a hidden dependent comment: %v", err)
	}
	var marked bool
	if err := served.deps.System.Pool.QueryRow(t.Context(), `select seq > $2 from comment_list_marks
		where issue_key = $1 and comment_id = $3::uuid`, world.issue, before.watermark, reply).Scan(&marked); err != nil || !marked {
		t.Fatalf("hidden dependent marked past the kept list=%t (%v), want true", marked, err)
	}
	response := listRead(t, handler, target, listReadOptions{trees: true, gzip: true, etag: etag})
	if response.Code == http.StatusNotModified {
		t.Fatal("alice's old validator was answered 304 after a writer changed the hidden comment's scope")
	}
	answer := commentListBody(t, response, "alice's list after bob changed the anchor")
	if got := questionDocumentOf(t, answer, root, "alice's list after bob changed the anchor"); got != second.Artifact.ID {
		t.Fatalf("the root names %s, want the replacement document %s", got, second.Artifact.ID)
	}
	if got := replyBlockDocumentOf(t, answer, reply, "alice's list after bob changed the anchor"); got != `"`+second.Artifact.ID+`"` {
		t.Fatalf("the hidden reply's quoted block names %s, want the replacement document %s", got, second.Artifact.ID)
	}
	if whole := wholeCommentList(t, served, privateNodeAuthor(), issueOwner(world.issue), "", true); !bytes.Equal(answer, whole) {
		t.Fatalf("alice's kept list differs from a full authorized read:\n\tkept: %s\n\twhole: %s", abbreviate(answer), abbreviate(whole))
	}
	after := served.commentLists.get(key)
	if keptRowOf(after, root) == keptRowOf(before, root) || keptRowOf(after, reply) == keptRowOf(before, reply) {
		t.Fatal("the kept list reused a hidden dependent's stale row")
	}
	if keptRowOf(after, unrelated) != keptRowOf(before, unrelated) {
		t.Fatal("the authorized reread rebuilt the unrelated comment instead of updating the kept list")
	}
	var role string
	var hidden int
	if err := served.deps.Store.Pool.QueryRow(viewer, `select current_user::text,
		(select count(*) from comments where id = $1::uuid)`, reply).Scan(&role, &hidden); err != nil {
		t.Fatal(err)
	}
	if role != store.RequestRole || hidden != 0 {
		t.Fatalf("maintenance exposed dependent comments to the writer: role=%s rows=%d", role, hidden)
	}
}

func TestAWarmedCommentListShowsEachReaderItsOwnRowsAndCopiedParties(t *testing.T) {
	t.Parallel()
	const author, reader = "alice@example.com", "bob@example.com"
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t)})
	seedPeople(t, database, author, reader)
	issue := createTestIssue(t, handler, "WARMP", "A warmed list with protected sources")
	ordinary := decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "An ordinary comment."}, author)).ID
	authorOnly := decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The source author's private comment."}, author)).ID
	parties := decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment retaining copied source parties."}, author)).ID
	seedExec(t, database, "the comment's source-only reader", `update comments set reader_person = $2 where id = $1::uuid`, authorOnly, author)
	seedExec(t, database, "the comment's copied source parties", `update comments set copied_project_keys = '{}', copied_owner_required = true, copied_parties = array['person:' || $2::text] where id = $1::uuid`, parties, author)
	awaitBackgroundWrites(t, served)
	served.warmCommentLists(t.Context(), commentListWarmPlan{active: time.Hour, minComments: 1, lists: 10})
	read := func(login string, want []string) {
		t.Helper()
		served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
		body := commentListBody(t, listRead(t, handler, commentListOf(issue), listReadOptions{login: login, trees: true}), login+" reads the warmed list")
		var comments []model.Comment
		if err := json.Unmarshal(body, &comments); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(comments))
		for index, comment := range comments {
			ids[index] = comment.ID
		}
		slices.Sort(ids)
		want = slices.Sorted(slices.Values(want))
		if !slices.Equal(ids, want) {
			t.Fatalf("%s reads comments %v, want %v", login, ids, want)
		}
	}
	read(reader, []string{ordinary, parties})
	read(author, []string{ordinary, authorOnly, parties})
	read(reader, []string{ordinary, parties})
	for _, login := range []string{author, reader} {
		seedMember(t, database, deps, login, "restricted", "WARMP")
	}
	served.warmCommentLists(t.Context(), commentListWarmPlan{active: time.Hour, minComments: 1, lists: 10})
	read(author, []string{ordinary, authorOnly, parties})
	read(reader, []string{ordinary})
	read(author, []string{ordinary, authorOnly, parties})
	read(reader, []string{ordinary})
}
||||||| d853902591c6066fe414bd7f2036c97f2a665487

func TestARequestWriterInvalidatesAKeptCommentListWhoseDependentsAreHidden(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "SCOPER")
	handler, served := world.handler, world.served
	first := uploadDocument(t, handler, "/api/v1/issues/"+world.issue, "first.md", "# First\n\nThe first passage.\n")
	second := uploadDocument(t, handler, "/api/v1/issues/"+world.issue, "second.md", "# Second\n\nThe second passage.\n")
	root := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.",
		"anchor": map[string]any{"artifact": first.Artifact.Slug, "quote": "The first passage."}})
	reply := world.comment(t, map[string]any{"body": "On beta.", "reply_to": root, "reply_to_block": "b2"})
	unrelated := world.comment(t, map[string]any{"body": "An unchanged anchored comment.",
		"anchor": map[string]any{"artifact": first.Artifact.Slug, "quote": "The first passage."}})
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor()))
	if err != nil {
		t.Fatal(err)
	}
	setScopedNodeVisibility(t, served.deps.System, graphstore.KindComment, reply, privateNodeAuthor(), reserved)
	world.settle(t)
	target := commentListOf(world.issue)
	warmed := listRead(t, handler, target, browserListRead)
	etag := listETagOf(t, warmed, "alice's list before the anchor changed")
	beforeBody := commentListBody(t, warmed, "alice's list before the anchor changed")
	if got := questionDocumentOf(t, beforeBody, root, "alice's list before the anchor changed"); got != first.Artifact.ID {
		t.Fatalf("the root names %s before the write, want %s", got, first.Artifact.ID)
	}
	key := commentListKey{owner: world.issue, trees: true, sight: commentListSight(t, served, "alice")}
	before := served.commentLists.get(key)
	if before == nil || keptRowOf(before, root) == nil || keptRowOf(before, reply) == nil || keptRowOf(before, unrelated) == nil {
		t.Fatal("alice's read kept no complete comment list")
	}
	viewer := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"SCOPER"}, Person: "bob", Open: true})
	err = pgx.BeginFunc(viewer, served.deps.Store.Pool, func(tx pgx.Tx) error {
		var role string
		var hidden int
		if err := tx.QueryRow(viewer, `select current_user::text,
			(select count(*) from comments where id = $1::uuid)`, reply).Scan(&role, &hidden); err != nil {
			return err
		}
		if role != store.RequestRole || hidden != 0 {
			return fmt.Errorf("writer role=%s reads %d dependent comments, want dispatch_app and zero", role, hidden)
		}
		written, err := tx.Exec(viewer, `update comments
			set anchor = jsonb_build_object('artifact_id', $2::text, 'quote', 'The second passage.')
			where id = $1::uuid`, root, second.Artifact.ID)
		if err != nil {
			return err
		}
		if written.RowsAffected() != 1 {
			return fmt.Errorf("writer changed %d root comments, want one", written.RowsAffected())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("change the anchor under the request role with a hidden dependent comment: %v", err)
	}
	var marked bool
	if err := served.deps.System.Pool.QueryRow(t.Context(), `select seq > $2 from comment_list_marks
		where issue_key = $1 and comment_id = $3::uuid`, world.issue, before.watermark, reply).Scan(&marked); err != nil || !marked {
		t.Fatalf("hidden dependent marked past the kept list=%t (%v), want true", marked, err)
	}
	response := listRead(t, handler, target, listReadOptions{trees: true, gzip: true, etag: etag})
	if response.Code == http.StatusNotModified {
		t.Fatal("alice's old validator was answered 304 after a writer changed the hidden comment's scope")
	}
	answer := commentListBody(t, response, "alice's list after bob changed the anchor")
	if got := questionDocumentOf(t, answer, root, "alice's list after bob changed the anchor"); got != second.Artifact.ID {
		t.Fatalf("the root names %s, want the replacement document %s", got, second.Artifact.ID)
	}
	if got := replyBlockDocumentOf(t, answer, reply, "alice's list after bob changed the anchor"); got != `"`+second.Artifact.ID+`"` {
		t.Fatalf("the hidden reply's quoted block names %s, want the replacement document %s", got, second.Artifact.ID)
	}
	if whole := wholeCommentList(t, served, privateNodeAuthor(), issueOwner(world.issue), "", true); !bytes.Equal(answer, whole) {
		t.Fatalf("alice's kept list differs from a full authorized read:\n\tkept: %s\n\twhole: %s", abbreviate(answer), abbreviate(whole))
	}
	after := served.commentLists.get(key)
	if keptRowOf(after, root) == keptRowOf(before, root) || keptRowOf(after, reply) == keptRowOf(before, reply) {
		t.Fatal("the kept list reused a hidden dependent's stale row")
	}
	if keptRowOf(after, unrelated) != keptRowOf(before, unrelated) {
		t.Fatal("the authorized reread rebuilt the unrelated comment instead of updating the kept list")
	}
	var role string
	var hidden int
	if err := served.deps.Store.Pool.QueryRow(viewer, `select current_user::text,
		(select count(*) from comments where id = $1::uuid)`, reply).Scan(&role, &hidden); err != nil {
		t.Fatal(err)
	}
	if role != store.RequestRole || hidden != 0 {
		t.Fatalf("maintenance exposed dependent comments to the writer: role=%s rows=%d", role, hidden)
	}
}
=======
>>>>>>> origin/legion/i19-e812
