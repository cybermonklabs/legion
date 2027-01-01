//go:build testhooks

package going

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const GoingRunCallerCheckForTest = goingRunCallerCheck

const GoingRunStreamIdleForTest = goingRunStreamIdle

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ChooseGoingRouteForTest = ChooseGoingRoute

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
