//go:build testhooks

package platform

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const HorizonLagSecondsForTest = horizonLagSeconds

const HorizonObserveEveryForTest = horizonObserveEvery

var RequestKeyExpiredForTest = RequestKeyExpired

type RequestKeyReceivedForTest = requestKeyReceived

type ServerProcessForTest = serverProcess

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var SweepRequestInvocationsForTest = SweepRequestInvocations
