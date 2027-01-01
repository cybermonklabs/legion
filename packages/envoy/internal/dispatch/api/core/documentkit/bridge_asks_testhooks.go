//go:build testhooks

package documentkit

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var QueueApprovalGatesForTest = QueueApprovalGates
