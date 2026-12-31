package core

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type contentProtectionKey struct{}

type contentProtection struct {
	mu     sync.Mutex
	copied GoingCopyProtection
	listed map[string]*GoingCopyProtection
}

func withContentProtection(ctx context.Context) (context.Context, *contentProtection) {
	collected := &contentProtection{}
	return context.WithValue(ctx, contentProtectionKey{}, collected), collected
}

// CopiesContent reports whether an internal consumer copies the answer that ctx makes, so a read asks for the projects of
// its rows only then.
func CopiesContent(ctx context.Context) bool {
	_, copying := ctx.Value(contentProtectionKey{}).(*contentProtection)
	return copying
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
		collected.copied.Add(source)
		return
	}
	held := collected.listed[source.ID]
	if held == nil {
		held = &GoingCopyProtection{}
		collected.listed[source.ID] = held
	}
	held.Add(source)
}

func CollectIssueKeys(ctx context.Context, keys ...string) {
	for _, key := range keys {
		project := LegionProjectOf(key)
		CollectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
	}
}

func (c *contentProtection) take() GoingCopyProtection {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.copied
}

func showSession(ctx context.Context, session string) {
	collected, ok := ctx.Value(contentProtectionKey{}).(*contentProtection)
	if !ok {
		return
	}
	collected.mu.Lock()
	defer collected.mu.Unlock()
	if held := collected.listed[session]; held != nil {
		collected.copied.Join(held)
		delete(collected.listed, session)
	}
}

func (c *contentProtection) fillListed(ctx context.Context, s *Server) ([]string, error) {
	c.mu.Lock()
	var owed []displaymodel.SearchProtection
	for _, held := range c.listed {
		owed = append(owed, held.unfilled...)
		held.unfilled = nil
	}
	c.mu.Unlock()
	filled, err := s.fillSources(ctx, owed)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var unknown []string
	for _, source := range filled {
		if source.Unfilled && source.Table == "agent_sessions" {
			unknown = append(unknown, source.ID)
			continue
		}
		c.listed[source.ID].Add(source)
	}
	return unknown, nil
}
