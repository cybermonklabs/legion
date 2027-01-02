package supervise

func bringUp(h *harness) {
	h.t.Helper()
	if h.state() == StateQueued {
		h.must(RequestSpawn{Claim: h.token})
	}
	h.relaunched()
}
