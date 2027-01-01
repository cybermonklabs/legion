//go:build testhooks

package issuestest

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var RosterTestStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func AwaitRosterWaits(t *testing.T, served *api.ServerForTest, calls *atomic.Int32, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d reads to wait on the fetch in flight (the reads waiting)", want), func() (int32, bool) {
		if seen := calls.Load(); seen > 1 {
			t.Fatalf("the listener saw %d calls while it held the first, want 1: a read started a fetch of its own rather than wait on the one in flight", seen)
		}
		waiting := core.RosterCacheWaitingForTest(api.ServerRostersForTest(served)).Load()
		return waiting, waiting == want
	})
}
