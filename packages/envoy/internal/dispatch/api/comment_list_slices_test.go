package api

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listStatements records, on a traced pool, each statement sent on a context that carries
// countedRead: its SQL, and for a read of the blocks replies answer (refs.ReplyBlocks) how many
// replies it names, for a read of marked comments by id (readOwnerCommentsAmong) how many ids.
type listStatements struct {
	mu   sync.Mutex
	sent []listStatement
}

type listStatement struct {
	sql            string
	replies, among int
}

func (l *listStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) == nil {
		return ctx
	}
	statement := listStatement{sql: data.SQL}
	switch {
	case strings.Contains(data.SQL, "r.replies_to_block is not null") && len(data.Args) > 0:
		ids, _ := data.Args[0].([]string)
		statement.replies = len(ids)
	case strings.Contains(data.SQL, "id = any($3::uuid[])") && len(data.Args) > 2:
		ids, _ := data.Args[2].([]string)
		statement.among = len(ids)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, statement)
	return ctx
}

func (l *listStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the statements recorded since the last take.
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
// transaction to its commit, and those after that commit.
func snapshotOf(t *testing.T, sent []listStatement) (inside, after []listStatement) {
	t.Helper()
	begin := -1
	for index, statement := range sent {
		if begin < 0 && strings.HasPrefix(statement.sql, "begin") && strings.Contains(statement.sql, "repeatable read") {
			begin = index
		}
		if begin >= 0 && index > begin && statement.sql == "commit" {
			return sent[begin+1 : index], sent[index+1:]
		}
	}
	t.Fatalf("the read opened no repeatable-read transaction it committed:\n%s", listStatementLines(sent))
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

// A kept list's update reads in one repeatable-read transaction no more than one slice of what it
// reads: the blocks of at most commentListUpdateBounds.replies replies and the rows of at most
// .fresh marked comments. The rest it reads after that transaction commits, a slice a statement,
// and then it reads the list's stamp again; its answer is still the whole build's, built from the
// kept list. Here the bounds are 2 and 1, and the update reads the blocks of six replies - four
// kept rows and the two marked ones that answer a block, one of them a kept reply a mention was
// written on - and three marked comments.
func TestAKeptCommentListsUpdateReadsOneSliceInItsSnapshotAndTheRestAfterIt(t *testing.T) {
	t.Parallel()
	statements := &listStatements{}
	world := newTracedListWorld(t, "SLICED", statements)
	world.served.commentListBounds = commentListUpdateBounds{replies: 2, fresh: 1}
	parent := world.comment(t, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."})
	var replies []string
	for _, body := range []string{"One on beta.", "Two on beta.", "Three on beta.", "Four on beta.", "Five on beta."} {
		replies = append(replies, world.comment(t, map[string]any{"body": body, "reply_to": parent, "reply_to_block": "b2"}))
	}
	world.settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)

	world.comment(t, map[string]any{"body": "A comment written after the list was kept."})
	world.comment(t, map[string]any{"body": "Six on beta, after the list was kept.", "reply_to": parent, "reply_to_block": "b2"})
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
	count := func(statements []listStatement) (replies, among, blockReads, amongReads int) {
		for _, statement := range statements {
			replies, among = replies+statement.replies, among+statement.among
			if statement.replies > 0 {
				blockReads++
				if statement.replies > 2 {
					t.Errorf("a statement read the blocks of %d replies, want at most 2:\n%s", statement.replies, listStatementLines(sent))
				}
			}
			if statement.among > 0 {
				amongReads++
				if statement.among > 1 {
					t.Errorf("a statement read %d marked comments, want at most 1:\n%s", statement.among, listStatementLines(sent))
				}
			}
		}
		return replies, among, blockReads, amongReads
	}
	insideReplies, insideAmong, _, _ := count(inside)
	if insideReplies > 2 || insideAmong > 1 {
		t.Fatalf("the update's snapshot read the blocks of %d replies and %d marked comments, want at most 2 and 1:\n%s",
			insideReplies, insideAmong, listStatementLines(sent))
	}
	afterReplies, afterAmong, blockReads, amongReads := count(after)
	if insideReplies+afterReplies != 6 || insideAmong+afterAmong != 3 {
		t.Fatalf("the update read the blocks of %d replies and %d marked comments in all, want 6 and 3:\n%s",
			insideReplies+afterReplies, insideAmong+afterAmong, listStatementLines(sent))
	}
	if blockReads < 2 || amongReads != 2 {
		t.Fatalf("the update read %d slices of blocks and %d of marked comments after its snapshot, want at least 2 and 2:\n%s",
			blockReads, amongReads, listStatementLines(sent))
	}
	lastSlice := -1
	for index, statement := range after {
		if statement.replies > 0 || statement.among > 0 {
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

// An update whose reads fit their bounds reads in the one snapshot it always read in, and sends
// nothing after that transaction's commit: the warm read of a kept list costs what it cost before
// the bounds.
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
