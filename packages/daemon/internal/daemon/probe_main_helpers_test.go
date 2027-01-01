package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var linkUnderALiveTree = rootEdit{name: "a link under a live tree", field: "parent", after: liveParent}

func (r *xpRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), statement, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *xpRig) startReadmittedArchitect(serving uint64) error {
	r.t.Helper()
	return r.w.checkArchitectProcessStart(r.t.Context(), supervise.Claim{Token: mustClaimToken(r.t, xpRoot, claim.RoleArchitect), Project: "legion",
		Tree: xpRoot, Issue: xpRoot, Role: claim.RoleArchitect, Generation: r.issue().Generation, ServingGeneration: serving, State: supervise.StateLaunching})
}

func (h *historyRig) reserved() bool {
	h.t.Helper()
	var held bool
	if err := h.pool.QueryRow(h.t.Context(), `select exists (select 1 from admission_slot_reservations where issue = $1)`, xpRoot).Scan(&held); err != nil {
		h.t.Fatal(err)
	}
	return held
}
