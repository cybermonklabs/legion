// Package requestwake routes request-decision hints to this process's current readers.
// A hint carries only the request id, never a secret name or request state.
package requestwake

import "sync"

// Channel carries committed request ids over the broker's shared LISTEN connection.
const Channel = "broker_request_decided"

// Registry is ready at its zero value. It retains only active subscriptions, and is safe
// for concurrent registration, notification and removal. Request ids use the database's
// canonical UUID text; payloads are routed directly, without parsing or store reads.
type Registry struct {
	mu      sync.Mutex
	waiters map[string]map[chan struct{}]struct{}
}

// Register subscribes to id and returns a buffered wake and an idempotent unregister.
// Register before reading the row, and unregister on every exit. Wakes are hints to read
// again: queued duplicates coalesce, and the channel is never closed.
func (r *Registry) Register(id string) (<-chan struct{}, func()) {
	wake := make(chan struct{}, 1)
	r.mu.Lock()
	if r.waiters == nil {
		r.waiters = make(map[string]map[chan struct{}]struct{})
	}
	if r.waiters[id] == nil {
		r.waiters[id] = make(map[chan struct{}]struct{})
	}
	r.waiters[id][wake] = struct{}{}
	r.mu.Unlock()
	return wake, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		waiters := r.waiters[id]
		delete(waiters, wake)
		if len(waiters) == 0 {
			delete(r.waiters, id)
		}
	}
}

// Notify signals each current subscriber to id without blocking. Unknown ids retain
// nothing. Reconnects do not call Notify: a reader's fallback covers missed hints.
func (r *Registry) Notify(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for wake := range r.waiters[id] {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}
