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

// Hooks.ClientDialed is handed each client the replica dials before the replica uses it, so a test
// sets the bus's seam on each: at its start its answering, storage and pinned clients, and after
// its pinned connection ends, the pinned client that replaces it. The negative control is a replica
// that calls the hook only for its first pinned client, which misses the replacement.
func TestEachClientAReplicaDialsReachesClientDialed(t *testing.T) {
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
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
	if atStart := handed(); len(atStart) != 3 || !slices.Contains(atStart, original) {
		t.Fatalf("the started replica handed ClientDialed %v, want its answering and storage clients and its pinned client %p", atStart, original)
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
