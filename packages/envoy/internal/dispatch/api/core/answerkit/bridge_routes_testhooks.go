//go:build testhooks

package answerkit

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type RouteIndexV2EntryForTest = RouteIndexV2Entry
