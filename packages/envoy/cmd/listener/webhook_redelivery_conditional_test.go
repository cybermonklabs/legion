package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

// The sweep's client reads the App webhook's delivery listing conditionally. A second read of the
// same page sends the ETag of the first answer as If-None-Match, and a 304 answer replays the page
// the first read got. Fails if the second read sends no If-None-Match, or if the page read from a
// 304 differs from the first page.
func TestARepeatedDeliveryPageReadSendsTheFirstETagAndTakesA304AsTheSamePage(t *testing.T) {
	t.Parallel()
	const etag = `"deliveries-1"`
	var mu sync.Mutex
	var validators []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/app/hook/deliveries" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		validators = append(validators, r.Header.Get("If-None-Match"))
		mu.Unlock()
		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":7,"guid":"0f6e7d70-1b2c-11f0-8e3a-7d1f5c2b9a10","status_code":502,"status":"Bad Gateway","event":"check_run","action":"completed","redelivery":false,"delivered_at":"2026-12-27T10:00:00Z"}]`))
	}))
	t.Cleanup(server.Close)
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: server.URL})))
	if err != nil || settings == nil || settings.github == nil {
		t.Fatalf("the redelivery settings = %+v, %v; want a client", settings, err)
	}
	first, err := settings.github.DeliveryPage(context.Background(), "failure", "")
	if err != nil {
		t.Fatalf("the first read of the listing: %v", err)
	}
	second, err := settings.github.DeliveryPage(context.Background(), "failure", "")
	if err != nil {
		t.Fatalf("the second read of the listing, which GitHub answered 304: %v", err)
	}
	mu.Lock()
	sent := slices.Clone(validators)
	mu.Unlock()
	if !slices.Equal(sent, []string{"", etag}) {
		t.Fatalf("the two reads sent If-None-Match %q, want none and then %s", sent, etag)
	}
	if len(first.Attempts) != 1 || len(second.Attempts) != len(first.Attempts) || second.Attempts[0] != first.Attempts[0] {
		t.Fatalf("the page read from the 304 = %+v, want the first page %+v", second, first)
	}
}
