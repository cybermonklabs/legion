//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func CommentListOf(key string) string {
	return "/api/v1/issues/" + key + "/comments"
}

func CommentListValidator(t *testing.T, handler http.Handler, target, what string) string {
	t.Helper()
	return ListETagOf(t, ListRead(t, handler, target, ListReadOptions{Trees: true}), what)
}

func RequireMovedValidator(t *testing.T, handler http.Handler, target, before, write string) string {
	t.Helper()
	response := ListRead(t, handler, target, ListReadOptions{Trees: true, Etag: before})
	if response.Code == http.StatusNotModified {
		t.Fatalf("after %s, GET %s answers 304 to the validator %s it gave before: its reader is told nothing changed",
			write, target, before)
	}
	moved := ListETagOf(t, response, "GET "+target+" after "+write)
	if moved == before {
		t.Fatalf("after %s, GET %s answers the validator %s it gave before it", write, target, before)
	}
	return moved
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
