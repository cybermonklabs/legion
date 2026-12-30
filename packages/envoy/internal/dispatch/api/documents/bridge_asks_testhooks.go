//go:build testhooks

package documents

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ShapedAsksForTest = shapedAsks
