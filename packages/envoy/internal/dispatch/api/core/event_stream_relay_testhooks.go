//go:build testhooks

package core

import "github.com/sjawhar/envoy/internal/dispatch/events"

type relayTestHooks struct {
	aroundPage func() (ended func())
	aroundRead func() (ended func())
	afterRead  func(safe int64, gap events.Gap)
}

func (h *relayTestHooks) beforePage() (ended func()) { return begun(h.aroundPage) }

func (h *relayTestHooks) beforeRead() (ended func()) { return begun(h.aroundRead) }

func (h *relayTestHooks) runAfterRead(safe int64, gap events.Gap) {
	if h.afterRead != nil {
		h.afterRead(safe, gap)
	}
}

func begun(around func() (ended func())) (ended func()) {
	if around != nil {
		if ended := around(); ended != nil {
			return ended
		}
	}
	return func() {}
}
