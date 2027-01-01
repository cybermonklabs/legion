//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func LastIssueEventPayload(t *testing.T, database *store.Store, key string) map[string]any {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where issue_key = $1 order by id desc limit 1
	`, key).Scan(&raw); err != nil {
		t.Fatalf("read %s's newest event: %v", key, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode %s's newest event: %v", key, err)
	}
	return payload
}
