package daemon

import (
	"testing"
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

func TestTheCacheRemakeKindProofBuildsItsRuntimesFromItsConfiguration(t *testing.T) {
	t.Parallel()
	for _, phase := range []struct {
		name     string
		options  []burstableLiveRuntimeOption
		interval time.Duration
	}{
		{"before-restart", []burstableLiveRuntimeOption{cacheRemakeSlowRefresh}, cacheRemakeSlowInterval},
		{"after-restart", nil, 0},
	} {
		t.Run(phase.name, func(t *testing.T) {
			opts := kindProofOptionsWith(t, cacheRemakeProject, cacheRemakeConfig, burstableLiveRepository, cacheRemakeBranch,
				cacheRemakeResources, phase.options, cacheRemakeIssueA, cacheRemakeIssueB)
			if got := opts.GitHubRefreshInterval; got != phase.interval {
				t.Fatalf("runtime refresh interval option is %s, want %s (zero uses the runtime default)", got, phase.interval)
			}
		})
	}
}
