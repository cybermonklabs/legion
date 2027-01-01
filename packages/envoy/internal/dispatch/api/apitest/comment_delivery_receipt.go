//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func CommentDeliveryReceipts(t *testing.T, database *store.Store, commentID, target string, attempt int) string {
	t.Helper()
	var receipts string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(
			(payload ->> 'state') || '/' || coalesce(payload ->> 'error', '') || '/' ||
			coalesce(payload ->> 'reply_id', '') || '/' || coalesce(payload ->> 'session_id', ''),
			' | ' order by id
		), '')
		from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1
		  and payload ->> 'target' = $2 and (payload ->> 'attempt')::int = $3
	`, commentID, target, attempt).Scan(&receipts); err != nil {
		t.Fatalf("read delivery receipts: %v", err)
	}
	return receipts
}

func CommentAttemptRow(t *testing.T, database *store.Store, commentID, target string, attempt int) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(), `
		select state || '/' || coalesce(error, '') || '/' || coalesce(reply_id::text, '') || '/' ||
			coalesce(session_id, '')
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, target, attempt).Scan(&row); err != nil {
		t.Fatalf("read attempt row: %v", err)
	}
	return row
}
