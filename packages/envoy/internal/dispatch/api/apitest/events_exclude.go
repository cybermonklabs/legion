//go:build testhooks

package apitest

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type PagedEvent struct {
	ID   int64
	Seq  int
	Type string
}

func PagedEventsOf(events []core.ScopedEvent) []PagedEvent {
	page := make([]PagedEvent, len(events))
	for index, event := range events {
		page[index] = PagedEvent{ID: event.ID, Seq: event.Seq, Type: event.Type}
	}
	return page
}

func ReadFeed(t *testing.T, handler http.Handler, target string) []PagedEvent {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	return PagedEventsOf(DecodeBody[[]core.ScopedEvent](t, response))
}

func WithoutTypes(page []PagedEvent, types ...string) []PagedEvent {
	return slices.DeleteFunc(slices.Clone(page), func(event PagedEvent) bool {
		return slices.Contains(types, event.Type)
	})
}
