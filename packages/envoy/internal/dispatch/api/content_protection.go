package api

import (
	"context"
	"slices"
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

func copiesContent(ctx context.Context) bool {
	_, copying := ctx.Value(contentProtectionKey{}).(*contentProtection)
	return copying
}

func collectIssueKeys(ctx context.Context, keys ...string) {
	for _, key := range keys {
		project := legionProjectOf(key)
		collectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
	}
}

func (c *contentProtection) take() goingCopyProtection {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.copied
}

// fill gives the sources collected so far their keys. It leaves out, and answers, each session that has no row even
// then: nothing says who may read its title, and no later try would find more.
func (c *contentProtection) fill(ctx context.Context, s *server) ([]string, error) {
	copied := c.take()
	if err := s.fillGoingSources(ctx, &copied); err != nil {
		return nil, err
	}
	var unknown []string
	copied.unfilled = slices.DeleteFunc(copied.unfilled, func(source displaymodel.SearchProtection) bool {
		if source.Table != "agent_sessions" {
			return false
		}
		unknown = append(unknown, source.ID)
		return true
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.copied = copied
	return unknown, nil
}
