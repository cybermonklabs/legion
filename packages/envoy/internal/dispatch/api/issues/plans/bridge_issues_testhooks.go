//go:build testhooks

package plans

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type HandoffV2ForTest = handoffV2

const MaxRoleHolderSessionBytesForTest = maxRoleHolderSessionBytes
