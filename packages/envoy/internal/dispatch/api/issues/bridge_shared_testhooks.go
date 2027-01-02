//go:build testhooks

package issues

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CheckBlockRefForTest = CheckBlockRef

type CheckResultRecordedForTest = checkResultRecorded

type DeliveryRankOrderRequestForTest = deliveryRankOrderRequest

var EveryIssueReadPartForTest = everyIssueReadPart

const HandoffRequestLimitForTest = handoffRequestLimit

var IndexedCheckBlockForTest = indexedCheckBlock

type IssueCloseRefusalBodyForTest = issueCloseRefusalBody

type IssueCloseStateForTest = issueCloseState

type IssueDesignGatesForTest = issueDesignGates

type IssueProposedForTest = issueProposed

type IssueRoleHoldersForTest = issueRoleHolders

type PriorityReadAnswerForTest = priorityReadAnswer

var PriorityReadBatchForTest = priorityReadBatch

var PriorityReadQueryForTest = priorityReadQuery

const PriorityReadStatementTimeoutForTest = priorityReadStatementTimeout

type ProjectRankOrderAnswerForTest = projectRankOrderAnswer

type ProposedNodeForTest = proposedNode

type RunReportReturnInputForTest = runReportReturnInput

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AnyAdvancesFilterForTest = AnyAdvancesFilter

const NoAdvancesFilterForTest = NoAdvancesFilter

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
