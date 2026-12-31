//go:build testhooks

package core

type snippetTestHooks struct {
	lost     func(key string)
	compared func()
}

func (h *snippetTestHooks) beforeClaimWait(key string) {
	if h.lost != nil {
		h.lost(key)
	}
}

func (h *snippetTestHooks) afterCompare() {
	if h.compared != nil {
		h.compared()
	}
}
