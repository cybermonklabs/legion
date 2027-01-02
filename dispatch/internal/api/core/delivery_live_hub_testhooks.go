//go:build testhooks

package core

import "sync"

type hubTestHooks struct {
	observe func(deliveryHubNote)
}

func (h *hubTestHooks) note(n deliveryHubNote) {
	if h.observe != nil {
		h.observe(n)
	}
}

// generationTestHooks holds the channels of the tests that wait for a catch-up (catchUpNow).
type generationTestHooks struct {
	askedMu sync.Mutex
	asked   []chan struct{}
}

func (g *generationTestHooks) ask() <-chan struct{} {
	done := make(chan struct{})
	g.askedMu.Lock()
	defer g.askedMu.Unlock()
	g.asked = append(g.asked, done)
	return done
}

func (g *generationTestHooks) beforeHear() (ended func()) {
	g.askedMu.Lock()
	defer g.askedMu.Unlock()
	asked := g.asked
	g.asked = nil
	return func() {
		for _, done := range asked {
			close(done)
		}
	}
}

// catchUpNow returns once a catch-up that began after the call has ended. It asks inside the put,
// so that no hearing takes the test's channel without the read of the events that makes it catch up.
func (h *DeliveryHub) catchUpNow() {
	h.mu.Lock()
	g := h.generation
	h.mu.Unlock()
	if g == nil {
		return
	}
	var done <-chan struct{}
	g.inbox.put(func(heard *hubHeard) {
		heard.events = true
		done = g.hooks.ask()
	})
	select {
	case <-done:
	case <-g.ctx.Done():
	}
}
