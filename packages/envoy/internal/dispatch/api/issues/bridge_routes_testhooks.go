//go:build testhooks

package issues

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ReferenceRowV2ForTest = referenceRowV2

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const PriorityLevelsForTest = priorityLevels

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
