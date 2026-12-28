package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
)

type namedAgentsKey struct{}

// namedAgents are the agents that a request names in its body. Its answer keeps them in what the reader wrote through
// them: a hidden one must read as one that does not exist.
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
	ids := []string{r.PathValue("session_id"), strings.TrimSpace(requestSessionSent(r))}
	if named, _ := r.Context().Value(namedAgentsKey{}).(*namedAgents); named != nil {
		named.mu.Lock()
		defer named.mu.Unlock()
		ids = append(ids, named.ids...)
	}
	return ids
}
