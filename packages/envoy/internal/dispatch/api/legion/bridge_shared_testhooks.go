//go:build testhooks

package legion

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type PreparedPullForTest = preparedPull
