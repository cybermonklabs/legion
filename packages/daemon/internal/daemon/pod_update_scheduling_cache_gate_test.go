//go:build e2e

package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.RepositoryCacheGate    = (*schedulingRuntime)(nil)
	_ runtime.RepositoryCacheSweeper = (*schedulingRuntime)(nil)
	_ runtime.RepositoryCacheGate    = (*schedulingIssueRuntime)(nil)
	_ runtime.RepositoryCacheSweeper = (*schedulingIssueRuntime)(nil)
)

func (r *schedulingRuntime) IssueRepositoryCacheWait(issue string, repo ghrepo.Repository) error {
	return r.real.IssueRepositoryCacheWait(issue, repo)
}

func (r *schedulingRuntime) CheckIssueRepositoryCache(ctx context.Context, issue string, repo ghrepo.Repository) error {
	return r.real.CheckIssueRepositoryCache(ctx, issue, repo)
}

func (r *schedulingRuntime) SweepRepositoryCaches(ctx context.Context) error {
	return r.real.SweepRepositoryCaches(ctx)
}
