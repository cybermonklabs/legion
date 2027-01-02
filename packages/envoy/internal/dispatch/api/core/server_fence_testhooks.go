//go:build testhooks

package core

type fenceTestHooks struct {
	FenceMounted    func(name string) `json:"-" dispatch:"private"`
	AfterFenceCheck func()            `json:"-" dispatch:"private"`
}

func (h *fenceTestHooks) RunBeforeFenceMount(name string) {
	if h.FenceMounted != nil {
		h.FenceMounted(name)
	}
}

func (h *fenceTestHooks) RunAfterFenceCheck() {
	if h.AfterFenceCheck != nil {
		h.AfterFenceCheck()
	}
}
