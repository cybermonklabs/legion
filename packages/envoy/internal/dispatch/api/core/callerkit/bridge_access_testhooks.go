//go:build testhooks

package callerkit

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ErrCredentialExpiredForTest = ErrCredentialExpired

var ServiceTokenClaimsTokenIDForTest = ServiceTokenClaims.TokenID

var VerifyServiceTokenForTest = VerifyServiceToken
