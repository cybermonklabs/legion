package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listStatements records, on a traced pool, each statement sent on a context that carries
// countedRead: its SQL, and for a read of what replies name (refs.ReplyBlocksWithin) how many
// replies it names, for a read of the blocks themselves how many blocks by node, or the item whose
// blocks it reads by key, and for a read of marked comments by id (readOwnerCommentsAmong) how many
// ids. afterRead, where a test sets it, runs once each such statement has been read to its end,
// before the next is sent.
type listStatements struct {
	mu        sync.Mutex
	sent      []listStatement
	afterRead func(listStatement)
}

type listStatement struct {
	sql                    string
	replies, blocks, among int
	nodes                  []string
	item                   string
}

type listStatementKey struct{}

func (l *listStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) == nil {
		return ctx
	}
	statement := listStatement{sql: data.SQL}
	switch {
	case strings.Contains(data.SQL, "r.replies_to_block is not null") && len(data.Args) > 0:
		ids, _ := data.Args[0].([]string)
		statement.replies = len(ids)
	case strings.Contains(data.SQL, "b.node_id = any($1::text[])") && len(data.Args) > 0:
		statement.nodes, _ = data.Args[0].([]string)
		statement.blocks = len(statement.nodes)
	case strings.Contains(data.SQL, "where post.id = $2::uuid") && len(data.Args) > 1:
		statement.item, _ = data.Args[1].(string)
		statement.blocks = 1
	case strings.Contains(data.SQL, "id = any($3::uuid[])") && len(data.Args) > 2:
		ids, _ := data.Args[2].([]string)
		statement.among = len(ids)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, statement)
	return context.WithValue(ctx, listStatementKey{}, statement)
}

func (l *listStatements) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	statement, ok := ctx.Value(listStatementKey{}).(listStatement)
	l.mu.Lock()
	afterRead := l.afterRead
	l.mu.Unlock()
	if ok && afterRead != nil {
		afterRead(statement)
	}
}

func (l *listStatements) take() []listStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := l.sent
	l.sent = nil
	return sent
}

// newTracedListWorld is newAsOfThreadWorld on a pool statements traces, the caller's identity
// resolved on the untraced one.
func newTracedListWorld(t *testing.T, project string, statements *listStatements) *asOfThreadWorld {
	t.Helper()
	database := storetest.Open(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: newAsOfListener(t),
		store:    &store.Store{Pool: storetest.Traced(t, database.Pool, statements, nil)},
		identity: headerIdentity(database),
	})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Lists read in slices"}, "alice")
	asOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee", map[string]any{"assignee": "alice"}, "alice")
	world := &asOfThreadWorld{handler: handler, served: served}
	world.issue = asOfIssue(t, handler, map[string]any{"project": project, "title": "A list read in slices"}).Key
	return world
}

// snapshotOf is the statements of sent from the update's begin of its repeatable-read
// transaction to its end, and those after that end. The transaction is read-only and
// store.Pool.RunReadOnly ends it with a rollback, which a commit would end the same.
func snapshotOf(t *testing.T, sent []listStatement) (inside, after []listStatement) {
	t.Helper()
	begin := -1
	for index, statement := range sent {
		if begin < 0 && strings.HasPrefix(statement.sql, "begin") && strings.Contains(statement.sql, "repeatable read") {
			begin = index
		}
		if begin >= 0 && index > begin && (statement.sql == "commit" || statement.sql == "rollback") {
			return sent[begin+1 : index], sent[index+1:]
		}
	}
	t.Fatalf("the read opened no repeatable-read transaction it ended:\n%s", listStatementLines(sent))
	return nil, nil
}

func listStatementLines(sent []listStatement) string {
	lines := make([]string, len(sent))
	for index, statement := range sent {
		lines[index] = strings.Join(strings.Fields(statement.sql), " ")
		if len(lines[index]) > 160 {
			lines[index] = lines[index][:160] + "…"
		}
	}
	return strings.Join(lines, "\n")
}

// A kept list's update whose reads pass its bounds reads in one repeatable-read transaction the
// stamp, the marks and the rows of at most commentListUpdateBounds.fresh marked comments. The rest
// it reads after that transaction ends: the other marked rows a slice a statement, what the
// replies name at most .replies replies a statement, and the blocks named with every block of one
// item in one statement, each block in one statement only; then it reads the list's stamp again,
// and its answer is still the whole build's, built from the kept list. Here the bounds are 2 and 1,
// and the update reads what six replies name - four kept rows and the two marked ones that answer a
// block, one of them a kept reply a mention was written on - the three blocks of the parent they
// answer, in one statement of their own though they pass the bound, and three marked comments.
func TestAKeptCommentListsUpdateReadsOneSliceInItsSnapshotAndTheRestAfterIt(t *testing.T) {
	t.Parallel()
	statements := &listStatements{}
	world := newTracedListWorld(t, "SLICED", statements)
	world.served.commentListBounds = commentListUpdateBounds{replies: 2, fresh: 1}
	parent := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."})
	var replies []string
	for _, reply := range []struct{ body, block string }{
		{"One on alpha.", "b1"}, {"Two on beta.", "b2"}, {"Three on beta.", "b2"}, {"Four on gamma.", "b3"}, {"Five on beta.", "b2"},
	} {
		replies = append(replies, world.comment(t, map[string]any{"body": reply.body, "reply_to": parent, "reply_to_block": reply.block}))
	}
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)

	world.comment(t, map[string]any{"body": "A comment written after the list was kept."})
	world.comment(t, map[string]any{"body": "Six on gamma, after the list was kept.", "reply_to": parent, "reply_to_block": "b3"})
	if _, err := world.served.deps.Store.Pool.Exec(context.Background(), `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:s1', 'steer', 's1')
	`, replies[0]); err != nil {
		t.Fatalf("write a mention on the first reply: %v", err)
	}
	world.settle(t)
	statements.take()
	target := commentListOf(world.issue)
	key := commentListKey{owner: world.issue, trees: true}
	before := world.served.commentLists.get(key)
	read := commentListBody(t, listRead(t, world.handler, target, listReadOptions{trees: true, gzip: true, counted: true}), "GET "+target)
	sent := statements.take()
	if !sharesRows(before, world.served.commentLists.get(key)) {
		t.Fatalf("GET %s was not built from the list the server kept", target)
	}
	if whole := wholeCommentList(t, world.served, issueOwner(world.issue), "", true); !bytes.Equal(read, whole) {
		t.Fatalf("GET %s answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s", target, abbreviate(read), abbreviate(whole))
	}

	inside, after := snapshotOf(t, sent)
	for _, statement := range inside {
		if statement.replies > 0 || statement.blocks > 0 || statement.among > 1 {
			t.Fatalf("the update's snapshot read what %d replies name, %d blocks and %d marked comments in one statement, want none, none and at most 1:\n%s",
				statement.replies, statement.blocks, statement.among, listStatementLines(sent))
		}
	}
	replyReads, blockReads, among := 0, 0, 0
	for _, statement := range inside {
		among += statement.among
	}
	nodes, keyed := map[string]int{}, map[string]int{}
	for _, statement := range after {
		if statement.replies > 2 || statement.among > 1 {
			t.Fatalf("a statement after the snapshot read what %d replies name and %d marked comments, want at most 2 and 1:\n%s",
				statement.replies, statement.among, listStatementLines(sent))
		}
		replyReads += statement.replies
		blockReads += min(statement.blocks, 1)
		among += statement.among
		for _, node := range statement.nodes {
			nodes[node]++
		}
		if statement.item != "" {
			keyed[statement.item]++
		}
	}
	if replyReads != 6 || among != 3 || blockReads != 1 || (len(nodes) != 3 && keyed[parent] != 1) {
		t.Fatalf("the update read what %d replies name, %d blocks by node and the parent's by its key %d times in %d statements, and %d marked comments, want 6, the parent's 3 in 1 and 3:\n%s",
			replyReads, len(nodes), keyed[parent], blockReads, among, listStatementLines(sent))
	}
	for node, reads := range nodes {
		if reads != 1 {
			t.Fatalf("the update read block %s in %d statements, want one:\n%s", node, reads, listStatementLines(sent))
		}
	}
	lastSlice := -1
	for index, statement := range after {
		if statement.replies > 0 || statement.blocks > 0 || statement.among > 0 {
			lastSlice = index
		}
	}
	for _, statement := range after[lastSlice+1:] {
		if strings.Contains(statement.sql, "comment_watermarks") {
			return
		}
	}
	t.Fatalf("the update read no stamp of the list after its last slice:\n%s", listStatementLines(after))
}

// Replies that name one block show the one read of it however their reads are split: here an
// edit of the ask whose part two replies answer lands once the update has read what the first
// reply names and before it reads the second - a write no stamp of the list covers - and both
// replies still carry one text of the part, as one read of it found it. The first comment, which
// nothing writes again, is the row the answer keeps from the kept list.
func TestRepliesOfOneBlockShowOneReadOfItWhenAnAskEditLandsBetweenTheirReads(t *testing.T) {
	t.Parallel()
	statements := &listStatements{}
	world := newTracedListWorld(t, "ASKPART", statements)
	world.comment(t, map[string]any{"body": "A comment nothing writes again."})
	ask := createPartAsk(t, world.handler, world.issue, "Which day do we ship?",
		map[string]string{"label": "Monday", "description": "Ship at the start of the week."},
		map[string]string{"label": "Tuesday"})
	for _, body := range []string{"Monday works for us.", "Monday works for me too."} {
		world.comment(t, map[string]any{"body": body, "ask_id": ask.ID, "reply_to_block": "b2"})
	}
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)
	world.served.commentListBounds = commentListUpdateBounds{replies: 1}
	world.comment(t, map[string]any{"body": "A comment written after the list was kept."})
	world.settle(t)

	edited := false
	statements.mu.Lock()
	statements.afterRead = func(statement listStatement) {
		if statement.replies == 0 || edited {
			return
		}
		edited = true
		editPartAskOptions(t, world.handler, ask.ID, "edit the ask between the replies' reads",
			map[string]string{"label": "Monday", "description": "Ship on Monday morning."},
			map[string]string{"label": "Tuesday"})
	}
	statements.mu.Unlock()
	statements.take()
	target := commentListOf(world.issue)
	key := commentListKey{owner: world.issue, trees: true}
	before := world.served.commentLists.get(key)
	read := commentListBody(t, listRead(t, world.handler, target, listReadOptions{trees: true, gzip: true, counted: true}), "GET "+target)
	sent := statements.take()
	if !edited {
		t.Fatalf("GET %s read nothing a reply names, so no edit landed between its reads:\n%s", target, listStatementLines(sent))
	}
	if !sharesRows(before, world.served.commentLists.get(key)) {
		t.Fatalf("GET %s was not built from the list the server kept", target)
	}
	var comments []model.Comment
	if err := json.Unmarshal(read, &comments); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	var texts []string
	for _, comment := range comments {
		if comment.ReplyBlock != nil {
			texts = append(texts, comment.ReplyBlock.Text)
		}
	}
	if len(texts) != 2 || texts[0] != texts[1] {
		t.Fatalf("GET %s answers the part the two replies name as %q, want one text of it twice:\n%s", target, texts, listStatementLines(sent))
	}
}

// A write of the list that lands between an update's snapshot and its slices - here the delete of
// the comment whose block every kept reply answers, which the blocks read after it show and the
// kept row of that comment does not - is read again: the update finds the stamp moved after its
// slices and reads from the kept list again, so its answer is the list as the delete left it,
// built from the kept list, and never the deleted comment beside replies that show it deleted.
// The first comment, which nothing writes again, is the row the answer keeps from the kept list.
func TestAWriteBetweenAKeptListsSnapshotAndItsSlicesIsReadAgain(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "OVERTAKEN")
	world.served.commentListBounds = commentListUpdateBounds{replies: 1}
	world.comment(t, map[string]any{"body": "A comment nothing writes again."})
	parent := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."})
	for _, body := range []string{"One on beta.", "Two on beta.", "Three on beta."} {
		world.comment(t, map[string]any{"body": body, "reply_to": parent, "reply_to_block": "b2"})
	}
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)
	world.comment(t, map[string]any{"body": "A comment written after the list was kept."})
	world.settle(t)

	deletes := 0
	world.served.afterCommentListSnapshot = func() {
		if deletes == 0 {
			asOfWrite(t, world.handler, http.MethodDelete, "/api/v1/comments/"+parent, nil, "alice")
			world.settle(t)
		}
		deletes++
	}
	requireBrowserListBuilt(t, world, "after a delete landed between its snapshot and its slices", true)
	if deletes < 2 {
		t.Fatalf("the update ran its slices %d times, want a second run once the delete overtook the first", deletes)
	}
}

// An update reads at most commentListUpdateBounds.marks marks past the kept watermark: a list
// with more is built whole rather than read comment by comment from the kept list. Here the bound
// is 2 and three comments are written after the list was kept.
func TestAKeptCommentListWithMoreMarksThanItsUpdateReadsIsBuiltWhole(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "MARKED")
	world.served.commentListBounds = commentListUpdateBounds{marks: 2}
	world.comment(t, map[string]any{"body": "The first comment."})
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)
	world.comment(t, map[string]any{"body": "The second comment."})
	world.settle(t)
	requireBrowserListBuilt(t, world, "after one comment was written", true)
	for _, body := range []string{"The third comment.", "The fourth comment.", "The fifth comment."} {
		world.comment(t, map[string]any{"body": body})
	}
	world.settle(t)
	requireBrowserListBuilt(t, world, "after three comments were written", false)
}

// An update whose reads fit their bounds reads in one snapshot and sends nothing after that
// transaction's commit, so the warm read of a kept list with few changes takes no statement and
// no round trip beyond that one transaction's.
func TestAKeptCommentListsUpdateWithinItsBoundsReadsInOneSnapshot(t *testing.T) {
	t.Parallel()
	statements := &listStatements{}
	world := newTracedListWorld(t, "SNAPPED", statements)
	parent := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."})
	world.comment(t, map[string]any{"body": "On beta.", "reply_to": parent, "reply_to_block": "b2"})
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)
	world.comment(t, map[string]any{"body": "A comment written after the list was kept."})
	world.settle(t)
	statements.take()
	target := commentListOf(world.issue)
	commentListBody(t, listRead(t, world.handler, target, listReadOptions{trees: true, gzip: true, counted: true}), "GET "+target)
	inside, after := snapshotOf(t, statements.take())
	replies, among := 0, 0
	for _, statement := range inside {
		replies, among = replies+statement.replies, among+statement.among
	}
	if replies != 1 || among != 1 {
		t.Fatalf("the update's snapshot read the blocks of %d replies and %d marked comments, want 1 and 1:\n%s",
			replies, among, listStatementLines(inside))
	}
	for _, statement := range after {
		if statement.replies > 0 || statement.among > 0 || strings.Contains(statement.sql, "comment_watermarks") {
			t.Fatalf("the update read after its snapshot's commit:\n%s", listStatementLines(after))
		}
	}
}

// A list whose update read an item that moved during every read of it in slices answers what it
// read, but keeps neither the list nor its bytes and sends no validator: the item's blocks may show
// parts of different writes, which no stamp of the list names, so no later read may be served from
// them. Here the update reads the blocks three replies name, of a parent of five blocks, in slices
// with two replies a statement and a limit of three blocks for a read by key - by key in ranges of
// three, since the parent holds fewer than replyBlockKeyRange blocks for each named one - while
// each statement of its slices is followed by a write of the parent's blocks that moves no counter
// of the list; once the writes stop, the next read with no change of the list's counters reads the
// parent's blocks again.
func TestAnUnsettledCommentListIsNeitherKeptNorValidated(t *testing.T) {
	t.Parallel()
	statements := &listStatements{}
	world := newTracedListWorld(t, "UNSETTLED", statements)
	world.served.commentListBounds = commentListUpdateBounds{replies: 2, items: 3}
	parent := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma.\n\nDelta.\n\nEpsilon."})
	for _, block := range []string{"b1", "b2", "b3"} {
		world.comment(t, map[string]any{"body": "On " + block + ".", "reply_to": parent, "reply_to_block": block})
	}
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)
	world.comment(t, map[string]any{"body": "A comment written after the list was kept."})
	world.settle(t)
	statements.take()

	var writing atomic.Bool
	writing.Store(true)
	statements.afterRead = func(statement listStatement) {
		if statement.blocks == 0 || !writing.Load() {
			return
		}
		if _, err := world.served.deps.Store.Pool.Exec(context.Background(), `
			with written as (
				update comment_blocks set excerpt = excerpt || '.' where comment_id = $1::uuid and block_id = 'b1'
			)
			update comment_block_state set revision = revision + 1 where comment_id = $1::uuid
		`, parent); err != nil {
			t.Errorf("write the parent's blocks: %v", err)
		}
	}
	target := commentListOf(world.issue)
	unsettled := listRead(t, world.handler, target, listReadOptions{trees: true, gzip: true, counted: true})
	commentListBody(t, unsettled, "GET "+target+" while the parent is written")
	if etag := unsettled.Header().Get("ETag"); etag != "" {
		t.Fatalf("GET %s answered an unsettled read under the validator %s", target, etag)
	}
	writing.Store(false)
	statements.take()
	again := listRead(t, world.handler, target, listReadOptions{trees: true, gzip: true, counted: true})
	commentListBody(t, again, "GET "+target+" once the writes stopped")
	read := 0
	for _, statement := range statements.take() {
		read += statement.blocks
	}
	if read == 0 {
		t.Fatalf("GET %s after an unsettled read read no block: it was served what the unsettled read kept", target)
	}
	if again.Header().Get("ETag") == "" {
		t.Fatalf("GET %s once the writes stopped answered under no validator", target)
	}
}
