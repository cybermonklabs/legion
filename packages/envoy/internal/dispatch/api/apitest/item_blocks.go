//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func CommentBlockLayout(t *testing.T, database *store.Store, commentID string) (string, int) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, position is not null, changed_revision from comment_blocks
		where comment_id = $1 order by position nulls last, length(block_id), block_id
	`, commentID)
	if err != nil {
		t.Fatalf("read the blocks of comment %s: %v", commentID, err)
	}
	defer rows.Close()
	parts := []string{}
	for rows.Next() {
		var id string
		var live bool
		var changed int
		if err := rows.Scan(&id, &live, &changed); err != nil {
			t.Fatalf("scan a block of comment %s: %v", commentID, err)
		}
		if !live {
			id = "-" + id
		}
		parts = append(parts, fmt.Sprintf("%s@%d", id, changed))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of comment %s: %v", commentID, err)
	}
	var revision int
	var owed bool
	var sum *string
	if err := database.Pool.QueryRow(context.Background(), `
		select revision, exists (select from refs_forms_owed where kind = 'comment' and id = comment_id), body_sha256
		from comment_block_state where comment_id = $1
	`, commentID).Scan(&revision, &owed, &sum); err != nil {
		t.Fatalf("read the block state of comment %s: %v", commentID, err)
	}
	if owed || sum == nil {
		t.Fatalf("comment %s is owed a block index after its write (owed=%v, body_sha256=%v)", commentID, owed, sum)
	}
	return strings.Join(parts, " "), revision
}

// OweItemIndex owes a comment or a question its block index as a write that no index followed does.
func OweItemIndex(t *testing.T, database *store.Store, kind refs.ItemKind, id string) {
	t.Helper()
	SeedExec(t, database, "owe "+string(kind)+" "+id+" its index",
		`insert into refs_forms_owed (kind, id) values ($1, $2::uuid) on conflict (kind, id) do nothing`, string(kind), id)
}

func RequireCommentBlocks(t *testing.T, database *store.Store, commentID, step, layout string, revision int) {
	t.Helper()
	gotLayout, gotRevision := CommentBlockLayout(t, database, commentID)
	if gotLayout != layout || gotRevision != revision {
		t.Fatalf("%s: blocks = %q at revision %d, want %q at revision %d", step, gotLayout, gotRevision, layout, revision)
	}
}

func CommentBlockText(t *testing.T, database *store.Store, commentID, blockID string, revision int) (*string, bool) {
	t.Helper()
	var text *string
	err := database.Pool.QueryRow(context.Background(), `
		select text from comment_block_texts where comment_id = $1 and block_id = $2 and revision <= $3
		order by revision desc limit 1
	`, commentID, blockID, revision).Scan(&text)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false
		}
		t.Fatalf("read the text of %s of comment %s at revision %d: %v", blockID, commentID, revision, err)
	}
	return text, true
}

func EditCommentAs(t *testing.T, handler http.Handler, commentID, body string, baseRevision *int, blocks []map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	input := map[string]any{"body": body}
	if baseRevision != nil {
		input["base_revision"] = *baseRevision
	}
	if blocks != nil {
		input["blocks"] = blocks
	}
	return DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID, input, "alice")
}

func RequireEdit(t *testing.T, step string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", step, response.Code, response.Body.String())
	}
}

func CarriedBlocks(pairs ...any) []map[string]any {
	blocks := []map[string]any{}
	for i := 0; i+1 < len(pairs); i += 2 {
		blocks = append(blocks, map[string]any{"id": pairs[i], "from": pairs[i+1]})
	}
	return blocks
}

func OweBlockGrammar(t *testing.T, database *store.Store, kind, id string) refs.Owed {
	t.Helper()
	owed := refs.Owed{Queue: refs.BlockGrammarOwed, Kind: kind, ID: id}
	if err := database.Pool.QueryRow(context.Background(), `
		insert into block_grammar_owed (kind, id) values ($1, $2::uuid)
		on conflict (kind, id) do update set enqueued_at = now()
		returning enqueued_at
	`, kind, id).Scan(&owed.EnqueuedAt); err != nil {
		t.Fatalf("owe %s %s an index with the block grammar: %v", kind, id, err)
	}
	return owed
}

func MessageBlockLayout(t *testing.T, database *store.Store, messageID string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select b.block_id, b.type, b.excerpt, b.made_at = m.created_at and b.changed_at = m.created_at
		       and b.node_id = 'message/' || m.id::text || '#' || b.block_id
		from message_blocks b join messages m on m.id = b.message_id
		where b.message_id = $1 and b.position is not null order by b.position
	`, messageID)
	if err != nil {
		t.Fatalf("read the blocks of message %s: %v", messageID, err)
	}
	defer rows.Close()
	parts := []string{}
	for rows.Next() {
		var id, nodeType, excerpt string
		var facts bool
		if err := rows.Scan(&id, &nodeType, &excerpt, &facts); err != nil {
			t.Fatalf("scan a block of message %s: %v", messageID, err)
		}
		if !facts {
			t.Fatalf("block %s of message %s: made_at, changed_at or node_id disagree with the message", id, messageID)
		}
		parts = append(parts, id+":"+nodeType+":"+excerpt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of message %s: %v", messageID, err)
	}
	var owed bool
	var sum *string
	if err := database.Pool.QueryRow(context.Background(), `
		select owed_at is not null, body_sha256 from message_block_state where message_id = $1
	`, messageID).Scan(&owed, &sum); err != nil {
		t.Fatalf("read the block state of message %s: %v", messageID, err)
	}
	if owed || sum == nil {
		t.Fatalf("message %s is owed a block index after its write (owed=%v, body_sha256=%v)", messageID, owed, sum)
	}
	return strings.Join(parts, " | ")
}

func BlockOf(node model.GraphNode, kind, id string) bool {
	return node.Kind == "block" && node.Parent != nil && node.Parent.Kind == kind && node.Parent.ID == id
}

func ItemBlockRefs(t *testing.T, database *store.Store, kind, itemID string) []string {
	t.Helper()
	table, column := "comment_block_refs", "comment_id"
	if kind == "message" {
		table, column = "message_block_refs", "message_id"
	}
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, to_kind, to_id, from_node = $2 || '/' || `+column+`::text || '#' || block_id
		from `+table+` where `+column+` = $1 order by block_id, to_kind, to_id
	`, itemID, kind)
	if err != nil {
		t.Fatalf("read the block mentions of %s %s: %v", kind, itemID, err)
	}
	defer rows.Close()
	found := []string{}
	for rows.Next() {
		var block, toKind, toID string
		var node bool
		if err := rows.Scan(&block, &toKind, &toID, &node); err != nil {
			t.Fatalf("scan a block mention of %s %s: %v", kind, itemID, err)
		}
		if !node {
			t.Fatalf("block mention %s of %s %s has the wrong from_node", block, kind, itemID)
		}
		found = append(found, block+"->"+toKind+":"+toID)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block mentions of %s %s: %v", kind, itemID, err)
	}
	return found
}

func DescribeItemBlocks(blocks []displaymodel.ItemBlock) string {
	parts := make([]string, len(blocks))
	for index, block := range blocks {
		changed := 0
		if block.ChangedRevision != nil {
			changed = *block.ChangedRevision
		}
		parts[index] = fmt.Sprintf("%s:%s:%d-%d:%d:%s:%s", block.ID, block.Type, block.From, block.To, changed, block.Text, block.Ref)
	}
	return strings.Join(parts, " | ")
}
