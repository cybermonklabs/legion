//go:build testhooks

package issues

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BoundIssueReadAtCutForTest = boundIssueReadAtCut

type CheckResultRecordedForTest = checkResultRecorded

const EventFeedRouteForTest = eventFeedRoute

var FindEndUnderIssueForTest = findEndUnderIssue

const IssueReadAtCutStatementTimeoutForTest = issueReadAtCutStatementTimeout
