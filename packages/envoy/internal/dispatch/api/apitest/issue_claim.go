//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type ClaimedIssue struct {
	Status string `json:"status"`
	Claim  *struct {
		Actor struct {
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Origin *struct {
				SessionTitle string `json:"session_title"`
			} `json:"origin"`
		} `json:"actor"`
		At string `json:"at"`
	} `json:"claim"`
	LegionManagedStatus *bool `json:"legion_managed_status,omitempty"`
}

type LiveRegistry struct {
	mu  sync.Mutex
	ids []string
}

func (r *LiveRegistry) Set(ids ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = ids
}

func (r *LiveRegistry) Snapshot() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	sessions := make([]map[string]any, 0, len(r.ids))
	for _, id := range r.ids {
		sessions = append(sessions, map[string]any{"session_id": id, "title": "worker " + id})
	}
	return sessions
}

func ClaimListener(t *testing.T, live *LiveRegistry, gate func(lookup int)) *httptest.Server {
	t.Helper()
	var lookups atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions := live.Snapshot()
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			if gate != nil {
				gate(int(lookups.Add(1)))
			}
			for _, session := range sessions {
				if session["session_id"] == sessionID {
					_ = json.NewEncoder(w).Encode(session)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + sessionID})
		case r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(sessions)
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

func AwaitLookup(t *testing.T, lookups <-chan int, want int) {
	t.Helper()
	if got := testwait.Receive(t, fmt.Sprintf("the request's listener lookup %d", want), lookups); got != want {
		t.Fatalf("listener lookup %d, want lookup %d", got, want)
	}
}

func ClaimActorBody(id, title string) map[string]any {
	return map[string]any{
		"kind":   "session",
		"id":     id,
		"origin": map[string]any{"session_title": title},
	}
}
