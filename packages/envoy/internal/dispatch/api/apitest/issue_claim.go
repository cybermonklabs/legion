//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// LiveRegistry is the set of the sessions that are live on the Envoy of ClaimListener.
type LiveRegistry struct {
	mu    sync.Mutex
	ids   []string
	envoy *envoytest.Envoy
}

func (r *LiveRegistry) Set(ids ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gone := r.ids
	r.ids = ids
	if r.envoy != nil {
		r.envoy.Forget(gone...)
		r.envoy.Set(r.sessions()...)
	}
}

func (r *LiveRegistry) sessions() []envoytest.Session {
	sessions := make([]envoytest.Session, 0, len(r.ids))
	for _, id := range r.ids {
		sessions = append(sessions, envoytest.Live(id, "worker "+id))
	}
	return sessions
}

// ClaimListener is an Envoy with the sessions of live. Each look at one session's presence goes through gate first.
func ClaimListener(t *testing.T, live *LiveRegistry, gate func(lookup int)) *envoytest.Envoy {
	t.Helper()
	live.mu.Lock()
	defer live.mu.Unlock()
	live.envoy = envoytest.New(t, live.sessions()...)
	if gate != nil {
		var lookups atomic.Int32
		live.envoy.Before(func(_ context.Context, call envoytest.Call) error {
			if call.Ask == envoytest.AskPresent {
				gate(int(lookups.Add(1)))
			}
			return nil
		})
	}
	return live.envoy
}

func AwaitLookup(t *testing.T, lookups <-chan int, want int) {
	t.Helper()
	if got := testwait.Receive(t, fmt.Sprintf("the request's lookup %d", want), lookups); got != want {
		t.Fatalf("Envoy took lookup %d, want lookup %d", got, want)
	}
}

func ClaimActorBody(id, title string) map[string]any {
	return map[string]any{
		"kind":   "session",
		"id":     id,
		"origin": map[string]any{"session_title": title},
	}
}
