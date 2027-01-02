//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func MessageAttempts(t *testing.T, database *store.Store, messageID string) []model.MessageDelivery {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select `+inboxsql.CommentDeliveryColumns+` from comment_deliveries where comment_id = $1 order by attempt, target
	`, messageID)
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", messageID, err)
	}
	defer rows.Close()
	attempts := []model.MessageDelivery{}
	for rows.Next() {
		attempt, err := conversationkit.ScanCommentDeliveryForTest(rows)
		if err != nil {
			t.Fatalf("scan an attempt of %s: %v", messageID, err)
		}
		attempts = append(attempts, core.MessageDeliveryOfForTest(attempt))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempts of %s: %v", messageID, err)
	}
	return attempts
}
