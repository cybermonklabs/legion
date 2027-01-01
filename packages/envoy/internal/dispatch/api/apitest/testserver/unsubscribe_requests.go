//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SeedUnsubscribeEvent(t *testing.T, database *store.Store, own core.OwnerForTest, eventType string, actor model.Actor, payload any, createdAt time.Time) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed event: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written, err := events.NewBroker().Append(ctx, tx, core.OwnerEventForTest(own, eventType, actor, payload))
	if err != nil {
		t.Fatalf("append %s: %v", eventType, err)
	}
	if !createdAt.IsZero() {
		if _, err := tx.Exec(ctx, `update events set created_at = $2 where id = $1`, written.ID, createdAt.UTC()); err != nil {
			t.Fatalf("set created_at on event %d: %v", written.ID, err)
		}
		written.CreatedAt = createdAt.UTC()
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", eventType, err)
	}
	return written
}
