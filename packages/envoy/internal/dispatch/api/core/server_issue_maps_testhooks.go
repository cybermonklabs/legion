//go:build testhooks

package core

import "context"

type issueMapsTestHooks struct {
	BeforeDuplicateRead func(ctx context.Context) error `json:"-" dispatch:"private"`
	NearCopyGateRun     func()                          `json:"-" dispatch:"private"`
}

func (h *issueMapsTestHooks) BeforeDuplicateReadForAPI(ctx context.Context) error {
	if h.BeforeDuplicateRead == nil {
		return nil
	}
	return h.BeforeDuplicateRead(ctx)
}

func (h *issueMapsTestHooks) BeforeNearCopyGate() {
	if h.NearCopyGateRun != nil {
		h.NearCopyGateRun()
	}
}
