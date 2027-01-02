//go:build testhooks

package messagekit

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var MessageDeliveryOfForTest = MessageDeliveryOf

var PastWaitingOnStatementForTest = pastWaitingOnStatement
