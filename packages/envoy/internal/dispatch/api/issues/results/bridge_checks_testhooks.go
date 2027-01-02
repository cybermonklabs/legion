//go:build testhooks

package results

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerCompatibilityCurrencyForTest = answerCompatibilityCurrency

type CheckResultDryRunForTest = checkResultDryRun

var CheckResultLineForTest = checkResultLine

var CompatibilityCurrencyForTest = compatibilityCurrency

const LinkedPullRequestReadsForTest = linkedPullRequestReads

func NewResolvedCheckForTest(f ResolvedCheckFieldsForTest) *ResolvedCheck {
	return &ResolvedCheck{CheckBlockRef: f.CheckBlockRef}
}

var ReadResultForTest = (*Server).readResult

type ResolvedCheckFieldsForTest struct {
	CheckBlockRef CheckBlockRef
}
