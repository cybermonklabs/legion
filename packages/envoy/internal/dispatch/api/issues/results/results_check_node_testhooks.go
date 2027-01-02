//go:build testhooks

package results

import "context"

// CheckNodeResolvedHookForTest is the context key of a func() a result write calls each time it
// has resolved a check node, before it takes the owner locks: a test changes the node there to
// make the write's resolution stale.
type CheckNodeResolvedHookForTest struct{}

func checkNodeResolved(ctx context.Context) {
	if hook, ok := ctx.Value(CheckNodeResolvedHookForTest{}).(func()); ok {
		hook()
	}
}
