package github

import (
	"context"
	"log/slog"

	"time"
)

const gitHubSnippetEvictionRetry = time.Second

func (s *Server) RunGitHubSnippetEvictions(ctx context.Context, wake <-chan struct{}) {
	pool, err := s.ReadyPool()
	if err != nil {
		slog.Warn("dispatch: the GitHub snippet eviction loop has no database and does not run", "error", err)
		return
	}
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-retry:
		}
		retry = nil
		removed, err := s.GithubSnippets.EvictInvalidated(ctx, pool)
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
