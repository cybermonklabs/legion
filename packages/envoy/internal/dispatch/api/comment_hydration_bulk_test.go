package api

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATruncateAndReloadMarksBothRemovedAndLoadedCommentOwners(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	one := createInteractionIssue(t, handler, "BULKOLD", "The removed comment's owner", "The first spec.\n")
	two := createInteractionIssue(t, handler, "BULKNEW", "The reloaded comment's owner", "The second spec.\n")
	moved := createThreadComment(t, handler, one.Key, map[string]any{"body": "Reloaded elsewhere."}, "alice")
	gone := createThreadComment(t, handler, one.Key, map[string]any{"body": "Not reloaded."}, "bob")
	beforeMoved, _ := markReading(t, database.Pool, one.Key, moved.ID)
	beforeGone, _ := markReading(t, database.Pool, one.Key, gone.ID)
	beforeNew, _ := markReading(t, database.Pool, two.Key, moved.ID)
	oneTarget, twoTarget := commentListOf(one.Key), commentListOf(two.Key)
	oneTag := commentListValidator(t, handler, oneTarget, "the list before its comments are truncated")
	twoTag := commentListValidator(t, handler, twoTarget, "the list before a comment is reloaded into it")
	loaded, message := uuid.NewString(), uuid.NewString()
	tx := beginRowTx(t, database)
	execNamed(t, tx, "truncate the old comments and record their owners", `truncate public.comments cascade`)
	execNamed(t, tx, "load comments into the old and new lists", `insert into comments (id, issue_key, author, body) values
		($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Reloaded elsewhere.'),
		($3::uuid, $4, '{"kind":"user","id":"bob"}', 'A new comment in the old list.')`, moved.ID, two.Key, loaded, one.Key)
	execNamed(t, tx, "load a message whose identity is already covered by the truncate", `insert into messages (id, issue_key, author, body)
		values ($1::uuid, $2, '{"kind":"session","id":"s1"}', 'A message loaded with the comments.')`, message, two.Key)
	execNamed(t, tx, "make the reloaded comment depend on the loaded message", `update comments set replies_to_block = 'message/' || $2::text || '#absent'
		where id = $1::uuid`, moved.ID, message)
	commitTx(t, tx, "the truncate and reload in one transaction")
	for _, row := range []struct {
		owner, comment string
		before         int64
	}{
		{one.Key, moved.ID, beforeMoved},
		{one.Key, gone.ID, beforeGone},
		{two.Key, moved.ID, beforeNew},
		{one.Key, loaded, beforeMoved},
	} {
		watermark, mark := markReading(t, database.Pool, row.owner, row.comment)
		if watermark <= row.before || mark <= row.before {
			t.Errorf("truncate/reload owner %s comment %s has watermark/mark %d/%d, want both above %d", row.owner, row.comment, watermark, mark, row.before)
		}
	}
	var facts, comments, goneDependencies int
	if err := database.Pool.QueryRow(testwait.Context(t), `select
		(select count(*) from comment_scope_facts), (select count(*) from comments),
		(select count(*) from comment_scope_dependencies where comment_id = $1::uuid)`, gone.ID).Scan(&facts, &comments, &goneDependencies); err != nil {
		t.Fatal(err)
	}
	if facts != 2 || comments != 2 || goneDependencies != 0 {
		t.Fatalf("truncate/reload left facts/comments/gone dependencies = %d/%d/%d, want 2/2/0", facts, comments, goneDependencies)
	}
	requireMovedValidator(t, handler, oneTarget, oneTag, "the removed and replacement comments")
	requireMovedValidator(t, handler, twoTarget, twoTag, "the reloaded comment in its new owner")
	requireCommentHydrationRowsMatchWalk(t, database.Pool, true)
	requirePagedCommentHydrationLive(t, served, issueOwner(one.Key), "the old list after truncate and reload")
	requirePagedCommentHydrationLive(t, served, issueOwner(two.Key), "the new list after truncate and reload")
}
