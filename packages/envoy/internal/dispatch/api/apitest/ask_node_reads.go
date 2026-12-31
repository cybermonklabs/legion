//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SettleAskAsTheCatchUp(t *testing.T, database *store.Store, askID string, change asks.Change) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the catch-up's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := asks.SettleAtOnce(ctx, tx, askID, change); err != nil {
		t.Fatalf("state the answer state of ask %s: %v", askID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the catch-up's write: %v", err)
	}
}

func DescribedAnswer(answer *model.AskAnswer) string {
	encoded, _ := json.Marshal(answer)
	return string(encoded)
}
