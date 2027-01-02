//go:build testhooks

package sightkit

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CurrentTaskArchitectForTest = CurrentTaskArchitect

var ReadTaskPlanHolderForTest = ReadTaskPlanHolder

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
