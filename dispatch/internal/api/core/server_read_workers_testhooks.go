//go:build testhooks

package core

import "github.com/cybermonklabs/legion/dispatch/internal/duty"

type readWorkersTestHooks struct {
	// ReadWorkers counts the read workers alone, for the tests that wait for them: ReadWork also
	// holds work that lasts as long as the server.
	ReadWorkers duty.Work `json:"-" dispatch:"private"`
}

func (h *readWorkersTestHooks) aroundReadWorker(work func(), start func(func()) bool) bool {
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
