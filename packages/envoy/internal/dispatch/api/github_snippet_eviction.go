package api

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// gitHubSnippetEvictionRetry is how long the eviction loop waits before it reads the durable
// generations again after a read failed. No notification asks for that read again, and a failed
// read removes nothing, so the loop asks again itself.
const gitHubSnippetEvictionRetry = time.Second

// runGitHubSnippetEvictions removes this process's hot copies of each repository whose durable
// invalidation generation moved, until ctx ends. wake is the shared listener's wake on
// store.GitHubAuthorityChannel (pglisten.Hub.Wake): the hub signals it after each notification,
// which a committed GitHub authority event sends (store.EndGitHubAuthority), and after each LISTEN
// that succeeds, the first one included. On each signal the loop compares the generations it
// recorded with the durable ones (evictInvalidated), so a notification that this process missed
// while it had no connection is caught up after the reconnect. The notification only says when to
// look: the durable generation decides what is removed, and each snippet request reads that
// generation before it returns lines whatever this loop has done. A hot copy holds immutable bytes
// and grants nothing, so an entry that waits for the next signal serves no reader more than its
// durable authority allows.
func (s *server) runGitHubSnippetEvictions(ctx context.Context, wake <-chan struct{}) {
	if s.deps.System == nil || s.deps.System.Pool == nil {
		slog.Warn("dispatch: the GitHub snippet eviction loop has no database and does not run")
		return
	}
	pool := s.deps.System.Pool
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-retry:
		}
		retry = nil
		removed, err := s.githubSnippets.evictInvalidated(ctx, pool)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: read the GitHub repository generations to remove hot snippet copies; reading again", "error", err,
				"retry_after", gitHubSnippetEvictionRetry)
			retry = time.After(gitHubSnippetEvictionRetry)
			continue
		}
		if len(removed) > 0 {
			slog.Info("dispatch: removed the hot snippet copies of repositories whose authority a GitHub event ended", "repositories", removed)
		}
	}
}

// evictInvalidated reads the durable generation of each repository that has an entry kept here
// (generations), removes every kept entry of each repository whose durable generation differs from
// the one recorded, and answers those repositories, sorted. A repository with no durable row reads
// as generation zero. The read runs with no lock held, so requests go on while it waits. An entry
// kept while the read ran is removed too where its repository is removed, which costs that entry
// one read of the shared cache and never serves an older one.
func (c *gitHubSnippetFiles) evictInvalidated(ctx context.Context, pool *store.Pool) ([]string, error) {
	c.init()
	if c.compared != nil {
		defer c.compared()
	}
	c.mu.Lock()
	recorded := maps.Clone(c.generations)
	c.mu.Unlock()
	if len(recorded) == 0 {
		return nil, nil
	}
	durable, err := store.GitHubSnippets{Pool: pool}.Generations(ctx, slices.Collect(maps.Keys(recorded)))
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

// evictLocked removes every entry kept of repository, `owner/name`: its files, its paths that hold
// no lines to draw, the commits its links at a branch or a tag were read at, and its recorded
// generation. A read of it in flight finishes and keeps what it read, recorded under the
// generation its request read. The caller holds c.mu.
func (c *gitHubSnippetFiles) evictLocked(repository string) {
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
