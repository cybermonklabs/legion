//go:build testhooks

package core

import "context"

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ReferencesSinceWaitForTest = ReferencesSinceWait

// OnRequestPoolForTest is ctx as the handler of a route that sets OnRequestPool gets it.
func OnRequestPoolForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestPoolKey{}, true)
}
