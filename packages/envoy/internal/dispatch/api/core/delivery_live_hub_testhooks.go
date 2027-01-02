//go:build testhooks

package core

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
	g.inbox.Put(func(heard *hubHeard) {
		heard.Events = true
		done = g.hooks.Ask()
	})
	select {
	case <-done:
	case <-g.ctx.Done():
	}
}
