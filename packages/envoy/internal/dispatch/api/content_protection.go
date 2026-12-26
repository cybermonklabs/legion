package api

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type contentProtectionKey struct{}

type contentProtection struct {
	mu     sync.Mutex
	copied goingCopyProtection
}

func withContentProtection(ctx context.Context) (context.Context, *contentProtection) {
	collected := &contentProtection{}
	return context.WithValue(ctx, contentProtectionKey{}, collected), collected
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
	collected.copied.add(source)
}

func collectContentProtection(ctx context.Context, source displaymodel.SearchProtection) {
	CollectContentProtection(ctx, source)
}

func (c *contentProtection) take() goingCopyProtection {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.copied
}
