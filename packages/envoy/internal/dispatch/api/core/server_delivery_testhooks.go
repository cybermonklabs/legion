//go:build testhooks

package core

type deliveryTestHooks struct {
	BeforeTreeStore func() `json:"-" dispatch:"private"`
}

func (h *deliveryTestHooks) BeforeTreeStoreForAPI() (hold func()) {
	if h.BeforeTreeStore == nil {
		return func() {}
	}
	return h.BeforeTreeStore
}
