//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SettleAskAtOnce(t *testing.T, database *store.Store, askID string, change asks.Change) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answer state's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := asks.SettleAtOnce(ctx, tx, askID, change); err != nil {
		t.Fatalf("state the answer state of ask %s: %v", askID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answer state's write: %v", err)
	}
}

func DescribedAnswer(answer *model.AskAnswer) string {
	encoded, _ := json.Marshal(answer)
	return string(encoded)
}
