//go:build testhooks

package testserver

import (
	"context"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func recordSnapshotOnceBegan(ctx context.Context) {
	if expected, _ := ctx.Value(apitest.ExpectsLateSnapshots{}).(*atomic.Int64); expected != nil {
		expected.Add(1)
		return
	}
	if _, served := ctx.Value(core.MountKeyForTest{}).(*core.MountForTest); !served {
		return
	}
	apitest.LateSnapshots.Lock()
	defer apitest.LateSnapshots.Unlock()
	if apitest.LateSnapshots.Routes == nil {
		apitest.LateSnapshots.Routes = map[string]bool{}
	}
	apitest.LateSnapshots.Routes[core.RouteNameForTest(ctx)] = true
}
