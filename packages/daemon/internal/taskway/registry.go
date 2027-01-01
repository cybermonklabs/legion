package taskway

import (
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// Registry holds each claim's newest run that the daemon ordered with an agent program. The daemon
// fills it at boot from the store and writes it before it sends such an order. A record of a run the
// pod's launcher no longer has costs nothing: the layer then leaves the claim to the connection
// beneath it.
type Registry struct {
	mu   sync.RWMutex
	runs map[claim.Token]Run
}

func NewRegistry() *Registry { return &Registry{runs: map[claim.Token]Run{}} }

// Ordered records a run. A run older than the recorded one is left out, as the store leaves it out.
func (r *Registry) Ordered(token claim.Token, run Run) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if held, ok := r.runs[token]; ok && held.Generation > run.Generation {
		return
	}
	r.runs[token] = run
}

func (r *Registry) Forget(token claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.runs, token)
}

func (r *Registry) AgentRun(token claim.Token) (Run, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	run, ok := r.runs[token]
	return run, ok
}

// Runs names every run the daemon ordered this way. The daemon walks them to see which agent still
// waits for a task of its own.
func (r *Registry) Runs() map[claim.Token]Run {
	r.mu.RLock()
	defer r.mu.RUnlock()
	runs := make(map[claim.Token]Run, len(r.runs))
	for token, run := range r.runs {
		runs[token] = run
	}
	return runs
}
