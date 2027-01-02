//go:build testhooks

package statekit

import "context"

type IssueMapsTestHooks struct {
	BeforeDuplicateRead func(ctx context.Context) error `json:"-" dispatch:"private"`
	NearCopyGateRun     func()                          `json:"-" dispatch:"private"`
}

func (h *IssueMapsTestHooks) BeforeDuplicateReadForAPI(ctx context.Context) error {
	if h.BeforeDuplicateRead == nil {
		return nil
	}
	return h.BeforeDuplicateRead(ctx)
}

func (h *IssueMapsTestHooks) BeforeNearCopyGate() {
	if h.NearCopyGateRun != nil {
		h.NearCopyGateRun()
	}
}
