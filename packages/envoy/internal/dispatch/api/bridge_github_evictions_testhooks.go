//go:build testhooks

package api

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func ServerGitHubSnippetEvictionsForTest(v *server, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	return github.GitHubSnippetEvictionsForTest(&github.Server{Server: v.Server}, v.Deps.Store.Pool, wake, c)
}
