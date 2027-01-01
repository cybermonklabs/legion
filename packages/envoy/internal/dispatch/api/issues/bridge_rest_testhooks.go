//go:build testhooks

package issues

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BoundIssueReadAtCutForTest = boundIssueReadAtCut

const EventFeedRouteForTest = eventFeedRoute

const IssueReadAtCutStatementTimeoutForTest = issueReadAtCutStatementTimeout

type ResolvedCheckForTest = ResolvedCheck

var ServerResolveCheckForTest = (*Server).resolveCheck
