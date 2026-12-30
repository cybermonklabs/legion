package core

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type contentProtectionKey struct{}

type contentProtection struct {
	mu     sync.Mutex
	copied goingCopyProtection
	listed map[string]*goingCopyProtection
}

// CollectContentProtection retains the protection read with words that an internal consumer copies.
// It does nothing on an ordinary request that has no collector.
func CollectContentProtection(ctx context.Context, source displaymodel.SearchProtection) {
	collected, ok := ctx.Value(contentProtectionKey{}).(*contentProtection)
	if !ok {
		return
	}
	collected.mu.Lock()
	defer collected.mu.Unlock()
	if collected.listed == nil || source.ID == "" {
		collected.copied.add(source)
		return
	}
	held := collected.listed[source.ID]
	if held == nil {
		held = &goingCopyProtection{}
		collected.listed[source.ID] = held
	}
	held.add(source)
}

// CopiesContent reports whether ctx's request collects the protection of what it reads.
func CopiesContent(ctx context.Context) bool {
	_, copying := ctx.Value(contentProtectionKey{}).(*contentProtection)
	return copying
}

func CollectIssueKeys(ctx context.Context, keys ...string) {
	for _, key := range keys {
		project := LegionProjectOf(key)
		CollectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
	}
}

func (c *contentProtection) take() goingCopyProtection {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.copied
}
