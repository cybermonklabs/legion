//go:build testhooks

package statekit

type FenceTestHooks struct {
	FenceMounted    func(name string) `json:"-" dispatch:"private"`
	AfterFenceCheck func()            `json:"-" dispatch:"private"`
}

func (h *FenceTestHooks) RunBeforeFenceMount(name string) {
	if h.FenceMounted != nil {
		h.FenceMounted(name)
	}
}

func (h *FenceTestHooks) RunAfterFenceCheck() {
	if h.AfterFenceCheck != nil {
		h.AfterFenceCheck()
	}
}
