//go:build testhooks

package statekit

type snippetTestHooks struct {
	Lost     func(key string) `json:"-" dispatch:"private"`
	Compared func()           `json:"-" dispatch:"private"`
}

func (h *snippetTestHooks) beforeClaimWait(key string) {
	if h.Lost != nil {
		h.Lost(key)
	}
}

func (h *snippetTestHooks) afterCompare() {
	if h.Compared != nil {
		h.Compared()
	}
}
