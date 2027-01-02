//go:build testhooks

package checks

import "github.com/sjawhar/envoy/dispatchops/speccheckresults"

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type IssueChecksV2ForTest = issueChecksV2

const ReasonNoPullRequestForTest = reasonNoPullRequest

const ReasonNoRepositoryForTest = reasonNoRepository

type SpecCheckResultInputForTest = speccheckresults.SpecCheckResultInput

var ValidSpecCheckResultInputForTest = validSpecCheckResultInput
