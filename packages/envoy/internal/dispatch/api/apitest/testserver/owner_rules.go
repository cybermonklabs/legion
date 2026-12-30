//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func recordUndeclaredRule(ctx context.Context, route string, rule store.OwnerRule) {
	if expected, _ := ctx.Value(apitest.ExpectsUndeclaredRules{}).(*atomic.Int64); expected != nil {
		expected.Add(1)
		return
	}
	if _, served := ctx.Value(core.MountKeyForTest{}).(*core.MountForTest); !served {
		return
	}
	apitest.UndeclaredRules.Lock()
	defer apitest.UndeclaredRules.Unlock()
	if apitest.UndeclaredRules.Refusals == nil {
		apitest.UndeclaredRules.Refusals = map[string]bool{}
	}
	apitest.UndeclaredRules.Refusals[fmt.Sprintf("%s: %q", route, rule)] = true
}
