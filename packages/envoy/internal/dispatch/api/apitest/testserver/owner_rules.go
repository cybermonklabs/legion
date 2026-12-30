//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var undeclaredRules struct {
	sync.Mutex
	refusals map[string]bool
}

type expectsUndeclaredRules struct{}

// ExpectUndeclaredRules has heard count each refusal of an undeclared owner rule under the context it
// returns, and RunTests does not fail the run for one.
func ExpectUndeclaredRules(ctx context.Context, heard *atomic.Int64) context.Context {
	return context.WithValue(ctx, expectsUndeclaredRules{}, heard)
}

func recordUndeclaredRule(ctx context.Context, route string, rule store.OwnerRule) {
	if expected, _ := ctx.Value(expectsUndeclaredRules{}).(*atomic.Int64); expected != nil {
		expected.Add(1)
		return
	}
	if _, served := ctx.Value(core.MountKey{}).(*core.Mount); !served {
		return
	}
	undeclaredRules.Lock()
	defer undeclaredRules.Unlock()
	if undeclaredRules.refusals == nil {
		undeclaredRules.refusals = map[string]bool{}
	}
	undeclaredRules.refusals[fmt.Sprintf("%s: %q", route, rule)] = true
}

func refusedUndeclaredRules() []string {
	undeclaredRules.Lock()
	defer undeclaredRules.Unlock()
	return slices.Sorted(maps.Keys(undeclaredRules.refusals))
}
