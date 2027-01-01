//go:build testhooks

package conversations

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var PressTimeWaitForTest = (*PressTime).wait

const SessionAnswersOldestForTest = sessionAnswersOldest
