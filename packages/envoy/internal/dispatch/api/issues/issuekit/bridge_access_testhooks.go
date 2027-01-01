//go:build testhooks

package issuekit

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AllowedProjectLoginForTest = AllowedProjectLogin

var ReadCreateParentForTest = readCreateParent

var ValidateIssueParentForTest = validateIssueParent

var WriteBlockedByForTest = writeBlockedBy

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
