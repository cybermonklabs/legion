//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	ListedSession = "s-listed-files"
	ListedFile    = "photo.png"
)

func SeedListedFile(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', $2, 'image', '{"kind":"user","id":"alice"}')
	`, ListedSession, ListedFile); err != nil {
		t.Fatalf("write the conversation's file: %v", err)
	}
}
