//go:build testhooks

package core

type hubTestHooks struct {
	observe func(deliveryHubNote)
}

func (h *hubTestHooks) note(n deliveryHubNote) {
	if h.observe != nil {
		h.observe(n)
	}
}

type generationTestHooks struct {
	barrier chan chan struct{}
}

func newGenerationTestHooks() generationTestHooks {
	return generationTestHooks{barrier: make(chan chan struct{})}
}

func (g *generationTestHooks) catchUpAsked() <-chan chan struct{} { return g.barrier }

func (h *DeliveryHub) catchUpNow() {
	h.mu.Lock()
	g := h.generation
	h.mu.Unlock()
	if g == nil {
		return
	}
	done := make(chan struct{})
	select {
	case g.barrier <- done:
		<-done
	case <-g.ctx.Done():
	}
}
