package api

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (h *harness) retire(token claim.Token) {
	h.t.Helper()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		h.t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		h.t.Fatalf("retire claim: %v", err)
	}
}

func (h *harness) evict(token claim.Token) {
	h.supervisor.mu.Lock()
	defer h.supervisor.mu.Unlock()
	delete(h.supervisor.machines, token)
}
