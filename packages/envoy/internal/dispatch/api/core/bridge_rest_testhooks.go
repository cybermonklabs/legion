//go:build testhooks

package core

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var LockDirectPostForTest = LockDirectPost

var ReadJSONBodyForTest = ReadJSONBody

var RouteRowPolicyForTest = RouteRow.policy

var SocketRouteForTest = SocketRoute

type TestHookCallForTest = TestHookCall

var TestHookFanoutHeardForTest = (*TestHookFanout).heard

var TestHookFanoutUnansweredForTest = (*TestHookFanout).unanswered

type TestHookPartsForTest = TestHookParts

const TestHookTimeoutForTest = testHookTimeout

type TestHookWaitForTest = TestHookWait

const TestHooksChannelForTest = TestHooksChannel

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
