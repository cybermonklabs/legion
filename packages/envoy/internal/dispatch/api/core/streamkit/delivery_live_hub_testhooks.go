//go:build testhooks

package streamkit

import "sync"

type HubTestHooks struct {
	Observe func(DeliveryHubNote) `json:"-" dispatch:"private"`
}

func (h *HubTestHooks) Note(n DeliveryHubNote) {
	if h.Observe != nil {
		h.Observe(n)
	}
}

// generationTestHooks holds the channels of the tests that wait for a catch-up (catchUpNow).
type GenerationTestHooks struct {
	askedMu sync.Mutex
	asked   []chan struct{}
}

func (g *GenerationTestHooks) Ask() <-chan struct{} {
	done := make(chan struct{})
	g.askedMu.Lock()
	defer g.askedMu.Unlock()
	g.asked = append(g.asked, done)
	return done
}

func (g *GenerationTestHooks) BeforeHear() (ended func()) {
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
