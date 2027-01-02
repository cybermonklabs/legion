//go:build testhooks

package statekit

import "github.com/sjawhar/envoy/internal/dispatch/duty"

type ReadWorkersTestHooks struct {
	// ReadWorkers counts the read workers alone, for the tests that wait for them: ReadWork also
	// holds work that lasts as long as the server.
	ReadWorkers duty.Work `json:"-" dispatch:"private"`
}

func (h *ReadWorkersTestHooks) AroundReadWorker(work func(), start func(func()) bool) bool {
	h.ReadWorkers.Begin(1)
	if !start(func() {
		defer h.ReadWorkers.Done()
		work()
	}) {
		h.ReadWorkers.Done()
		return false
	}
	return true
}
