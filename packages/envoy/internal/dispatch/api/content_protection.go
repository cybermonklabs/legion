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
	// listed holds back, by session, what the roster's rows collect: the roster is cut after they are read, and a run
	// keeps only the projects of what it was shown. It is nil for every other read, whose answer shows all it collects.
	listed map[string]*goingCopyProtection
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

// showSession keeps what the roster held back for session, whose row its answer shows.
func showSession(ctx context.Context, session string) {
	collected, ok := ctx.Value(contentProtectionKey{}).(*contentProtection)
	if !ok {
		return
	}
	collected.mu.Lock()
	defer collected.mu.Unlock()
	if held := collected.listed[session]; held != nil {
		collected.copied.join(held)
		delete(collected.listed, session)
	}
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

// fillListed gives the sessions held back their keys. It leaves out, and answers, each session that has no row even
// then: nothing says who may read its title, and no later try would find more.
func (c *contentProtection) fillListed(ctx context.Context, s *server) ([]string, error) {
	c.mu.Lock()
	var owed []displaymodel.SearchProtection
	for _, held := range c.listed {
		owed = append(owed, held.unfilled...)
		held.unfilled = nil
	}
	c.mu.Unlock()
	filled, err := s.deps.Store.FillSources(ctx, owed)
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
		c.listed[source.ID].add(source)
	}
	return unknown, nil
}
