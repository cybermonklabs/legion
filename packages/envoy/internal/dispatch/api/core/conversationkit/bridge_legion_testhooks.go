//go:build testhooks

package conversationkit

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var LoadMessageDeliveryAttemptForTest = LoadMessageDeliveryAttempt

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
