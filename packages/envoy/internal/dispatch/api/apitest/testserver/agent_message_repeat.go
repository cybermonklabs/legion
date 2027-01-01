//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func MessageAttempts(t *testing.T, database *store.Store, messageID string) []model.MessageDelivery {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select `+conversationkit.MessageDeliveryColumnsForTest+` from message_deliveries where message_id = $1 order by attempt
	`, messageID)
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", messageID, err)
	}
	defer rows.Close()
	attempts := []model.MessageDelivery{}
	for rows.Next() {
		attempt, err := conversationkit.ScanMessageDeliveryForTest(rows)
		if err != nil {
			t.Fatalf("scan an attempt of %s: %v", messageID, err)
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempts of %s: %v", messageID, err)
	}
	return attempts
}
