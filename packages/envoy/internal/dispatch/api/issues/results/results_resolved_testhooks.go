//go:build testhooks

package results

import "context"

// CheckResolvedHookForTest is the context key of a func() a result write calls at each attempt,
// after it has resolved its check and before it takes the owner locks: a test changes what the
// resolution read there to make it stale.
type CheckResolvedHookForTest struct{}

func checkResolved(ctx context.Context) {
	if hook, ok := ctx.Value(CheckResolvedHookForTest{}).(func()); ok {
		hook()
	}
}
