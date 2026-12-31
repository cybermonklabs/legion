//go:build testhooks

package api

// What the tests of inbox alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var MisplacedIssueTargetsForTest = misplacedIssueTargets

var ServerAddRecordedWriteRecipientsForTest = (*server).AddRecordedWriteRecipients

var V2AskIDsForTest = v2AskIDs
