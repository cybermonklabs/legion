//go:build testhooks

package plans

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const HandoffRequestLimitForTest = handoffRequestLimit

type IssueRoleHoldersForTest = issueRoleHolders

type RunReportReturnInputForTest = runReportReturnInput
