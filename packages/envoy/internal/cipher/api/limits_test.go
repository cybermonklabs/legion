package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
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

func TestAPodAtAnEmptyCeilingIsRefusedByTheCeilingWhateverRunsBesideIt(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example:shared"
	limiter := newLauncherLimiter(LauncherLimits{
		PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 1},
		PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 1},
		PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 1},
	}, func(*http.Request) string { return "" }, time.Now)
	if _, refused := limiter.refuseLogin(httptest.NewRecorder(), account, "pod-spending-the-ceiling"); refused {
		t.Fatal("the first pod's login was refused, want the account's ceiling of 1 spent by it")
	}
	var byCeiling, other atomic.Int64
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			for range 500 {
				answer := httptest.NewRecorder()
				_, refused := limiter.refuseLogin(answer, account, "pod-at-the-ceiling")
				if refused && answer.Code == http.StatusTooManyRequests && strings.Contains(answer.Body.String(), `"code":"RATE_LIMITED"`) &&
					strings.Contains(answer.Body.String(), "too many token logins for this ServiceAccount") {
					byCeiling.Add(1)
				} else {
					other.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if byCeiling.Load() != 32000 || other.Load() != 0 {
		t.Fatalf("32,000 logins of a pod whose own bucket of 1 is whole, at an empty ceiling: %d refused 429 RATE_LIMITED by the ceiling, %d answered otherwise; want all 32,000 refused by the ceiling", byCeiling.Load(), other.Load())
	}
}
