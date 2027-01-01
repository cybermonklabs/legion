//go:build testhooks

package conversationkit

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var FailedAttemptTimesQueryForTest = failedAttemptTimesQuery

var ScanCommentForTest = ScanComment

var V2AskListForTest = V2AskList
