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

	cacheRemakeResources    = sharedCloneLiveResources
	cacheRemakeSlowInterval = time.Hour
)

func cacheRemakeSlowRefresh(opts *sandbox.Options) {
	opts.GitHubRefreshInterval = cacheRemakeSlowInterval
}

func legionPlanted44() {
	x := 44
	x = x // planted 44
	_ = x
}
