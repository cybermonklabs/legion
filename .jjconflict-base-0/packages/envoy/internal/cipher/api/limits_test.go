package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

var mountedRereadBuckets = []struct {
	name    string
	overall ratelimit.Limit
}{
	{"DefaultRereadOverallLimit", DefaultRereadOverallLimit},
	{"the GCP store's budget at MinReplicas", RereadOverallFor(gcp.RereadBudget, MinReplicas)},
}

func TestOneAddressNeverSustainsMoreThanHalfTheMountedRereadBucket(t *testing.T) {
	t.Parallel()
	for _, mounted := range mountedRereadBuckets {
		t.Run(mounted.name, func(t *testing.T) {
			address := RereadLimitFor(mounted.overall)
			if address.Every < 2*mounted.overall.Every {
				t.Fatalf("a process mounting %s (one reread every %s) gives one address one every %s; want at least %s — an address that refills faster than half the shared bucket can hold the fleet's reread budget at zero on its own, and the route takes no credential",
					mounted.name, mounted.overall.Every, address.Every, 2*mounted.overall.Every)
			}
		})
	}
}
