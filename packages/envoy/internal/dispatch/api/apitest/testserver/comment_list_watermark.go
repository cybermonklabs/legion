//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func CommentListValidator(t *testing.T, handler http.Handler, target, what string) string {
	t.Helper()
	return apitest.ListETagOf(t, ListRead(t, handler, target, apitest.ListReadOptions{Trees: true}), what)
}

func RequireMovedValidator(t *testing.T, handler http.Handler, target, before, write string) string {
	t.Helper()
	response := ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: before})
	if response.Code == http.StatusNotModified {
		t.Fatalf("after %s, GET %s answers 304 to the validator %s it gave before: its reader is told nothing changed",
			write, target, before)
	}
	moved := apitest.ListETagOf(t, response, "GET "+target+" after "+write)
	if moved == before {
		t.Fatalf("after %s, GET %s answers the validator %s it gave before it", write, target, before)
	}
	return moved
}
