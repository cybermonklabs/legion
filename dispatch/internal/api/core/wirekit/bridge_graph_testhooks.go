//go:build testhooks

package wirekit

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var PlanHeldReferencesForTest = PlanHeldReferences
