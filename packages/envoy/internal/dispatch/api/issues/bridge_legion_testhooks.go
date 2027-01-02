//go:build testhooks

package issues

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var IsReportAnswerKeyForTest = IsReportAnswerKey

type IssueDesignGateInputForTest = issueDesignGateInput

type ParentApprovalResponseForTest = parentApprovalResponse
