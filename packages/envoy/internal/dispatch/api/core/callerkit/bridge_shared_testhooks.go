//go:build testhooks

package callerkit

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CutTextForTest = CutText

var DelegationRefusalForTest = DelegationRefusal

var InsufficientScopeChallengeForTest = InsufficientScopeChallenge

var ScopelessCredentialForTest = ScopelessCredential

var ServiceAccountCredentialForTest = ServiceAccountCredential
