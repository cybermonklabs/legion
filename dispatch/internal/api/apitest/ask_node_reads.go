//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/asks"
	"github.com/cybermonklabs/legion/dispatch/internal/asks/askstest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func SettleAskAsRecorded(t *testing.T, database *store.Store, askID string, change asks.Change) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write of the ask's state: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := askstest.SettleAtOnce(ctx, tx, askID, change); err != nil {
		t.Fatalf("state the answer state of ask %s: %v", askID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write of the ask's state: %v", err)
	}
}

func DescribedAnswer(answer *model.AskAnswer) string {
	encoded, _ := json.Marshal(answer)
	return string(encoded)
}
