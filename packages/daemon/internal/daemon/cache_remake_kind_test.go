package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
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

func TestTheCacheRemakeKindProofBuildsItsRuntimesFromItsConfiguration(t *testing.T) {
	t.Parallel()
	opts := kindProofOptionsWith(t, cacheRemakeProject, cacheRemakeConfig, burstableLiveRepository, cacheRemakeBranch,
		cacheRemakeResources, []burstableLiveRuntimeOption{cacheRemakeSlowRefresh}, cacheRemakeIssueA, cacheRemakeIssueB)
	if got := opts.GitHubRefreshInterval; got != cacheRemakeSlowInterval {
		t.Fatalf("runtime refresh interval option is %s, want %s (zero uses the runtime default)", got, cacheRemakeSlowInterval)
	}
}
