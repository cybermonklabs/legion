package core

import (
	"context"
	"net/http"
	"strings"
	"sync"
)

type namedAgentsKey struct{}

type namedAgents struct {
	mu  sync.Mutex
	ids []string
}

func withNamedAgents(ctx context.Context) context.Context {
	return context.WithValue(ctx, namedAgentsKey{}, &namedAgents{})
}

func noteNamedAgent(ctx context.Context, id string) {
	if named, _ := ctx.Value(namedAgentsKey{}).(*namedAgents); named != nil {
		named.mu.Lock()
		defer named.mu.Unlock()
		named.ids = append(named.ids, id)
	}
}

func agentsNamedBy(r *http.Request) []string {
	ids := []string{r.PathValue("session_id"), strings.TrimSpace(RequestSessionSent(r))}
	if named, _ := r.Context().Value(namedAgentsKey{}).(*namedAgents); named != nil {
		named.mu.Lock()
		defer named.mu.Unlock()
		ids = append(ids, named.ids...)
	}
	return ids
}
