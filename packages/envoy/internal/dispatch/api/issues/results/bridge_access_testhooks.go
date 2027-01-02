//go:build testhooks

package results

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RefuseUncoveredCheckForTest = RefuseUncoveredCheck
