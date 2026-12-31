//go:build testhooks

package issues

import "github.com/sjawhar/envoy/dispatchwire/issues"

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var IsReportAcceptanceKeyForTest = IsReportAcceptanceKey

var IsReportRefusalKeyForTest = IsReportRefusalKey

type IssueDesignGateInputForTest = issues.DesignGate

type ParentApprovalResponseForTest = parentApprovalResponse
