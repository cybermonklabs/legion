//go:build testhooks

package resultkit

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DeployRecorderRowsAllowsForTest = DeployRecorderRows.allows
