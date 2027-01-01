//go:build testhooks

package issuekit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var IsUniqueViolationForTest = IsUniqueViolation

var LensKindNamedForTest = LensKindNamed

var LockExternalIssueCreationForTest = lockExternalIssueCreation

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
