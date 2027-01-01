package core

import (
	"context"

	"maps"
	"slices"
	"strings"

	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (c *GitHubSnippetFiles) EvictInvalidated(ctx context.Context, pool *store.Pool) ([]string, error) {
	c.init()
	defer c.hooks.afterCompare()
	c.mu.Lock()
	recorded := maps.Clone(c.generations)
	c.mu.Unlock()
	if len(recorded) == 0 {
		return nil, nil
	}
	durable, err := dispatchgithub.GenerationsForNobody(ctx, pool, slices.Collect(maps.Keys(recorded)))
	if err != nil {
		return nil, err
	}
	var removed []string
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := make(map[string]bool)
	for repository, generation := range recorded {
		if durable[repository] != generation {
			changed[repository] = true
			delete(c.generations, repository)
			removed = append(removed, repository)
		}
	}
	if len(changed) > 0 {
		ofChangedRepository := func(key string) bool {
			repository, _, _ := strings.Cut(key, "@")
			return changed[repository]
		}
		c.files.DeleteFunc(ofChangedRepository)
		c.undrawable.DeleteFunc(ofChangedRepository)
		for key := range c.branches {
			if ofChangedRepository(key) {
				delete(c.branches, key)
			}
		}
	}
	slices.Sort(removed)
	return removed, nil
}

func (c *GitHubSnippetFiles) evictLocked(repository string) {
	prefix := repository + "@"
	ofRepository := func(key string) bool { return strings.HasPrefix(key, prefix) }
	c.files.DeleteFunc(ofRepository)
	c.undrawable.DeleteFunc(ofRepository)
	for key := range c.branches {
		if ofRepository(key) {
			delete(c.branches, key)
		}
	}
	delete(c.generations, repository)
}
