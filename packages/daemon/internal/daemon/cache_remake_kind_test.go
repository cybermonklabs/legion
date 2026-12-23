//go:build e2e

package daemon

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

const (
	cacheRemakeProject = "REMAKE"
	cacheRemakeConfig  = "cache-remake"
	cacheRemakeBranch  = "master"
	cacheRemakeIssueA  = cacheRemakeProject + "-1"
	cacheRemakeIssueB  = cacheRemakeProject + "-2"

	// The same two issue pods and cache must fit beside the control plane on one hosted runner.
	cacheRemakeResources    = sharedCloneLiveResources
	cacheRemakeSlowInterval = time.Hour
)

func cacheRemakeSlowRefresh(opts *sandbox.Options) {
	opts.GitHubRefreshInterval = cacheRemakeSlowInterval
}
