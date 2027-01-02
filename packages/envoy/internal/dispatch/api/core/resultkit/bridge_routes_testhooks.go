//go:build testhooks

package resultkit

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CloseCheckReadRefusalForTest(v *CloseCheckRead) error { return v.Refusal }
