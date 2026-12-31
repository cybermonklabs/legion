//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func CommentListOf(key string) string {
	return "/api/v1/issues/" + key + "/comments"
}

func CommentWatermark(t *testing.T, database *store.Store, key string) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce((select seq from comment_watermarks where issue_key = $1), 0)`, key).Scan(&seq); err != nil {
		t.Fatalf("read %s's comment watermark: %v", key, err)
	}
	return seq
}
