package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// leadingMarkPost is a comment or a message whose body starts with U+FEFF, as the repair test
// writes it: first is the text a build that gives the mark to the first block cut for that block,
// mark included, and firstType the type that build read it as.
type leadingMarkPost struct {
	kind                    refs.ItemKind
	id, body                string
	first, firstType        string
	blocks, state, itemName string
}

// A comment and a message whose bodies start with U+FEFF, indexed as a build that gives that byte
// order mark to the first block indexed them - the first block's row at the hash of its text with
// the mark, the state's sum the body's, nothing owed and the windows written - read as not
// indexed: this build's split starts the first block past the mark (itemblocks.Split), so its
// hash is not the row's (indexedBlocks). The comment's first block is a paragraph either way; the
// message's, `\ufeff# Heading`, is a paragraph to that build and a heading to this one, a change of
// type itemblocks.Align keeps no id across. The seed and the triggers owe both items the leading
// mark's queue (item_block_mark_owed).
//
// While a process of another build serves, the tick's arm of that queue writes nothing and leaves
// the queue as it stood. Once none does, one tick indexes both items again: each reads as indexed,
// every block keeps the id it had, the heading's first block among them, each body stands byte for
// byte as it was written, and the queue is empty.
func TestAnItemIndexedWithItsLeadingMarkInItsFirstBlockIsIndexedAgainWithItsBlockIDs(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()
	service := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, handler, "MARK", "Index the leading mark again", "A spec")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "\ufeffplain words\n\nSecond."}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "\ufeff# Heading\n\nSecond."}, "alice")
	posts := []leadingMarkPost{{
		kind: refs.ItemComment, id: comment.ID, body: "\ufeffplain words\n\nSecond.",
		first: "\ufeffplain words", firstType: "paragraph",
		blocks: "comment_blocks", state: "comment_block_state", itemName: "comment_id",
	}, {
		kind: refs.ItemMessage, id: message.ID, body: "\ufeff# Heading\n\nSecond.",
		first: "\ufeff# Heading", firstType: "paragraph",
		blocks: "message_blocks", state: "message_block_state", itemName: "message_id",
	}}

	ids := map[string][]string{}
	for _, post := range posts {
		if body := storedPostBody(t, database, post); body != post.body {
			t.Fatalf("%s %s stores the body %q, want %q as written", post.kind, post.id, body, post.body)
		}
		ids[post.id] = currentPostBlockIDs(t, database, post)
		if len(ids[post.id]) != 2 {
			t.Fatalf("%s %s holds the blocks %v, want its two", post.kind, post.id, ids[post.id])
		}
		indexAsTheBuildThatGivesTheMarkToTheFirstBlock(t, database, post)
		if readsIndexed(t, database, post) {
			t.Fatalf("%s %s reads as indexed with its first block's row cut with the mark, want not indexed: this build's split starts that block past it",
				post.kind, post.id)
		}
	}
	queued := leadingMarkQueue(t, database)
	for _, post := range posts {
		if _, owed := queued[string(post.kind)+"/"+post.id]; !owed {
			t.Fatalf("the leading mark's queue holds %v, want %s %s among its rows", queued, post.kind, post.id)
		}
	}

	another := serveAnotherBuild(t, database)
	tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("the tick while another build serves: %v", err)
	}
	if !tick.AnotherBuild || tick.LeadingMarks != 0 {
		t.Errorf("the tick while another build serves found another build %t and indexed %d leading marks, want another build and none",
			tick.AnotherBuild, tick.LeadingMarks)
	}
	if got := leadingMarkQueue(t, database); !sameQueue(got, queued) {
		t.Errorf("the tick while another build serves left the leading mark's queue %v, want it as it stood, %v", got, queued)
	}
	for _, post := range posts {
		if readsIndexed(t, database, post) {
			t.Errorf("the tick while another build serves indexed %s %s, want it left to a tick no other build serves beside", post.kind, post.id)
		}
	}

	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1::uuid`, another); err != nil {
		t.Fatalf("take the process of another build out of the registry: %v", err)
	}
	tick, err = service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("the tick with this build serving alone: %v", err)
	}
	if tick.AnotherBuild || tick.LeadingMarks != len(posts) {
		t.Errorf("the tick with this build serving alone found another build %t and indexed %d leading marks, want no other build and %d",
			tick.AnotherBuild, tick.LeadingMarks, len(posts))
	}
	for _, post := range posts {
		if !readsIndexed(t, database, post) {
			t.Errorf("%s %s reads as not indexed after the tick, want indexed by this build's split", post.kind, post.id)
		}
		if got := currentPostBlockIDs(t, database, post); !slices.Equal(got, ids[post.id]) {
			t.Errorf("%s %s holds the blocks %v after the tick, want the ids it held, %v", post.kind, post.id, got, ids[post.id])
		}
		if body := storedPostBody(t, database, post); body != post.body {
			t.Errorf("%s %s stores the body %q after the tick, want %q byte for byte", post.kind, post.id, body, post.body)
		}
	}
	if got := leadingMarkQueue(t, database); len(got) != 0 {
		t.Errorf("the leading mark's queue holds %v after the tick, want it empty", got)
	}
}

// indexAsTheBuildThatGivesTheMarkToTheFirstBlock writes post's rows as a build that gives the
// body's leading U+FEFF to the first block leaves them: that block's row at the hash and the type
// of its text with the mark, the state's sum the body's and nothing owed, as this build's write
// left them, its windows written, so the window arm is owed nothing, and its row of the whole
// grammar's queue settled, as that build's own index of the text settles it.
func indexAsTheBuildThatGivesTheMarkToTheFirstBlock(t *testing.T, database *store.Store, post leadingMarkPost) {
	t.Helper()
	ctx := context.Background()
	if tag, err := database.Pool.Exec(ctx, `
		update `+post.blocks+` set text_sha256 = $2, type = $3 where `+post.itemName+` = $1::uuid and position = 0
	`, post.id, itemblocks.Hash(post.first), post.firstType); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write the first block of %s %s as that build cut it: %d rows, %v", post.kind, post.id, tag.RowsAffected(), err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update `+post.state+` set windows_owed_at = null where `+post.itemName+` = $1::uuid
	`, post.id); err != nil {
		t.Fatalf("settle the windows of %s %s: %v", post.kind, post.id, err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from refs_grammar_owed where kind = $1 and id = $2::uuid`, string(post.kind), post.id); err != nil {
		t.Fatalf("settle what the whole grammar's queue holds for %s %s: %v", post.kind, post.id, err)
	}
}

// readsIndexed reports whether post's blocks read as indexed: its stored body's split paired
// with its current rows by position and identity hash (indexedBlocks).
func readsIndexed(t *testing.T, database *store.Store, post leadingMarkPost) bool {
	t.Helper()
	stored, err := readItemBlockRows(context.Background(), database.Pool, post.kind, post.id)
	if err != nil {
		t.Fatalf("read the blocks of %s %s: %v", post.kind, post.id, err)
	}
	_, indexed, err := indexedBlocks(post.kind, post.id, stored)
	if err != nil {
		t.Fatalf("place the blocks of %s %s: %v", post.kind, post.id, err)
	}
	return indexed
}

// currentPostBlockIDs is the id of each current block row of post, in body order.
func currentPostBlockIDs(t *testing.T, database *store.Store, post leadingMarkPost) []string {
	t.Helper()
	stored, err := readItemBlockRows(context.Background(), database.Pool, post.kind, post.id)
	if err != nil {
		t.Fatalf("read the blocks of %s %s: %v", post.kind, post.id, err)
	}
	ids := make([]string, 0, len(stored.rows))
	for _, row := range stored.rows {
		ids = append(ids, row.blockID)
	}
	return ids
}

// storedPostBody is the body post's row stores.
func storedPostBody(t *testing.T, database *store.Store, post leadingMarkPost) string {
	t.Helper()
	stored, err := readItemBlockRows(context.Background(), database.Pool, post.kind, post.id)
	if err != nil {
		t.Fatalf("read the body of %s %s: %v", post.kind, post.id, err)
	}
	return stored.body
}

// leadingMarkQueue is every row of the leading mark's queue, keyed `<kind>/<id>`, with the
// enqueued_at it holds.
func leadingMarkQueue(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select kind || '/' || id::text, enqueued_at from item_block_mark_owed`)
	if err != nil {
		t.Fatalf("read the leading mark's queue: %v", err)
	}
	defer rows.Close()
	queue := map[string]time.Time{}
	for rows.Next() {
		var key string
		var at time.Time
		if err := rows.Scan(&key, &at); err != nil {
			t.Fatalf("scan the leading mark's queue: %v", err)
		}
		queue[key] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the leading mark's queue: %v", err)
	}
	return queue
}

// sameQueue reports whether two readings of the leading mark's queue hold the same rows at the
// same enqueued_at.
func sameQueue(got, want map[string]time.Time) bool {
	if len(got) != len(want) {
		return false
	}
	for key, at := range want {
		if other, held := got[key]; !held || !other.Equal(at) {
			return false
		}
	}
	return true
}

// serveAnotherBuild registers a live server process of another build than the test server's,
// which serves an unstamped build's empty commit, as processes.Register writes a process of this
// release's schema and owner lock protocol, its heartbeat an hour ahead so it stays live for the
// whole test, and answers its instance id.
func serveAnotherBuild(t *testing.T, database *store.Store) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, heartbeat_at, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), '1111111111111111111111111111111111111111', now() + interval '1 hour', $1, $2, $3)
		returning instance::text
	`, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a process of another build: %v", err)
	}
	return instance
}
