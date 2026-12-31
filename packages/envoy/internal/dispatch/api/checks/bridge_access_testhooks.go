//go:build testhooks

package checks

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RefuseRetractionOfUncoveredCheckForTest = RefuseRetractionOfUncoveredCheck
