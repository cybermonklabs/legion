//go:build testhooks

package access

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApplyDelegationPolicyForTest = ApplyDelegationPolicy

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
