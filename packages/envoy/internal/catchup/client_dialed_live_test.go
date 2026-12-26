//go:build natslive

package catchup_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachClientAReplicaDialsReachesClientDialed(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL())
	var mu sync.Mutex
	var dialed []*bus.Client
	handed := func() []*bus.Client {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(dialed)
	}
	service := catchuptest.StartWith(t, cluster, func(config *catchup.Config) {
		catchup.SetHooks(config, catchup.Hooks{
			PinnedURLs: []string{proxy.URL()},
			ClientDialed: func(client *bus.Client) {
				mu.Lock()
				defer mu.Unlock()
				dialed = append(dialed, client)
			},
		})
	})
	original, err := catchup.PinnedForTest(service)
	if err != nil {
		t.Fatalf("the started replica has no pinned client: %v", err)
	}
	if atStart := handed(); !slices.Contains(atStart, original) || !slices.Contains(atStart, catchup.AnswerClientForTest(service)) || !slices.Contains(atStart, catchup.StoreClientForTest(service)) || !slices.Contains(atStart, catchup.SendingClientForTest(service)) {
		t.Fatalf("the started replica did not report every client kind to ClientDialed: %v", atStart)
	}

	proxy.Cut()
	pinnedEnded(t, original)
	proxy.Restore()
	replacement := testwait.Until(t, "the pinned client that replaces the first", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(service)
		return client, err == nil && client != original
	})
	if got := handed(); !slices.Contains(got, replacement) {
		t.Fatalf("after its pinned connection ended, the replica handed ClientDialed %v, want the replacement pinned client %p among them", got, replacement)
	}
}
