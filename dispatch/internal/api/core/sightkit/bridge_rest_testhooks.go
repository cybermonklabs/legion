//go:build testhooks

package sightkit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var LockProvenSessionsSharedForTest = lockProvenSessionsShared

type ProjectResolverForTest = ProjectResolver

var ProofStoreFaultForTest = ProofStoreFault

var UnaddressedForTest = Unaddressed

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
