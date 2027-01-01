package github

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const gitHubSnippetEvictionRetry = time.Second

func (s *Server) RunGitHubSnippetEvictions(ctx context.Context, wake <-chan struct{}) {
	pool, err := s.ReadyPool()
	if err != nil {
		slog.Warn("dispatch: the GitHub snippet eviction loop has no database and does not run", "error", err)
		return
	}
	duty.RunWoken(ctx, s.gitHubSnippetEvictions(pool, wake, s.Clock()))
}

func (s *Server) gitHubSnippetEvictions(pool *store.Pool, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	return duty.WokenLoop{Wake: wake, Clock: c, Pass: func(ctx context.Context) time.Time {
		removed, err := s.GithubSnippets.EvictInvalidated(ctx, pool)
		if err != nil {
			if ctx.Err() != nil {
				return time.Time{}
			}
			slog.Warn("dispatch: read the GitHub repository generations to remove hot snippet copies; reading again", "error", err,
				"retry_after", gitHubSnippetEvictionRetry)
			return c.Now().Add(gitHubSnippetEvictionRetry)
		}
		if len(removed) > 0 {
			slog.Info("dispatch: removed the hot snippet copies of repositories whose authority a GitHub event ended", "repositories", removed)
		}
		return time.Time{}
	}}
}
