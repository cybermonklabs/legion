//go:build testhooks

package checks

import "github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type IssueChecksV2ForTest = issueChecksV2

const ReasonNoPullRequestForTest = checkkit.ReasonNoPullRequest

const ReasonNoRepositoryForTest = checkkit.ReasonNoRepository

type SpecCheckResultInputForTest = specCheckResultInput

var ValidSpecCheckResultInputForTest = validSpecCheckResultInput
