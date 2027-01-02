//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var GitHubCommitRefForTest = gitHubCommitRef

var LockDirectPostForTest = LockDirectPost

var ReadJSONBodyForTest = ReadJSONBody

var RouteRowPolicyForTest = RouteRow.policy

func RuleCallerViewerForTest(v *RuleCaller) model.Viewer { return v.Viewer }

var SocketRouteForTest = SocketRoute

type StatusChangeRefusalForTest = StatusChangeRefusal

type TestHookCallForTest = TestHookCall

var TestHookFanoutHeardForTest = (*TestHookFanout).heard

var TestHookFanoutUnansweredForTest = (*TestHookFanout).unanswered

type TestHookPartsForTest = TestHookParts

const TestHookTimeoutForTest = testHookTimeout

type TestHookWaitForTest = TestHookWait

const TestHooksChannelForTest = TestHooksChannel

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
