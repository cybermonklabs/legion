//go:build testhooks

package issues

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ClosureSettingsForTest = closureSettings

const CodeAskHoldsStateForTest = codeAskHoldsState

const CodeInvalidPointerForTest = codeInvalidPointer

const CodeNotProposedForTest = codeNotProposed

const CodeSettleNotPermittedForTest = codeSettleNotPermitted

const CodeStateNotWritableForTest = codeStateNotWritable

var IssueProposedQueryForTest = issueProposedQuery

var SetStatementBudgetForTest = setStatementBudget
