//go:build testhooks

package eventkit

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AskEventKindsForTest = AskEventKinds
