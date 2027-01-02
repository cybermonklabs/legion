//go:build testhooks

package statekit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var GitHubCommitRefForTest = gitHubCommitRef
