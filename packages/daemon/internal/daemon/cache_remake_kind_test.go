//go:build e2e

package daemon

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
)

const (
	cacheRemakeProject = "REMAKE"
	cacheRemakeConfig  = "cache-remake"
	cacheRemakeBranch  = "master"
	cacheRemakeIssueA  = cacheRemakeProject + "-1"
	cacheRemakeIssueB  = cacheRemakeProject + "-2"

	cacheRemakeResources    = sharedCloneLiveResources
	cacheRemakeSlowInterval = time.Hour
)

func cacheRemakeSlowRefresh(opts *sandbox.Options) {
	opts.GitHubRefreshInterval = cacheRemakeSlowInterval
}
