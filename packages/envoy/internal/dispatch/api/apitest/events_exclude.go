//go:build testhooks

package apitest

import (
	"net/http"
	"slices"
	"testing"
)

type PagedEvent struct {
	ID   int64  `json:"id"`
	Seq  int    `json:"seq"`
	Type string `json:"type"`
}

func ReadFeed(t *testing.T, handler http.Handler, target string) []PagedEvent {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	return DecodeBody[[]PagedEvent](t, response)
}

func WithoutTypes(page []PagedEvent, types ...string) []PagedEvent {
	return slices.DeleteFunc(slices.Clone(page), func(event PagedEvent) bool {
		return slices.Contains(types, event.Type)
	})
}
