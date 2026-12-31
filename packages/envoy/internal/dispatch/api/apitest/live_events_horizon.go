//go:build testhooks

package apitest

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func HoldEventInsert(t *testing.T, database *store.Store) (id int64, release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the event insert: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `select pg_current_xact_id()`); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("take the event insert's transaction id: %v", err)
	}
	if err := tx.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'test.open', '{"kind":"system","id":"test"}', '{}', false)
		returning id
	`).Scan(&id); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("insert the open event: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := tx.Commit(context.Background()); err != nil {
				t.Errorf("commit the open event: %v", err)
			}
		})
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return id, release
}
