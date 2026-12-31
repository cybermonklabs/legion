//go:build testhooks

package issues

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CheckBlockRefForTest = CheckBlockRef

type CheckResultRecordedForTest = checkResultRecorded

var ClosureBoundHitForTest = closureBoundHit

type ConstraintReadForTest = constraintRead

var DecisionEntriesReadForTest = decisionEntriesRead

type DecisionEntryForTest = decisionEntry

type DeliveryRankDecisionForTest = deliveryRankDecision

type DeliveryRankOrderRequestForTest = deliveryRankOrderRequest

type DeliveryRankRequestForTest = deliveryRankRequest

var EntryFactKindsForTest = entryFactKinds

var ErrClosureBudgetSpentForTest = errClosureBudgetSpent

var EveryIssueReadPartForTest = everyIssueReadPart

var GoneNodeUnderIssueQueryForTest = goneNodeUnderIssueQuery

const HandoffRequestLimitForTest = handoffRequestLimit

var IndexedCheckBlockForTest = indexedCheckBlock

type IssueCloseRefusalBodyForTest = issueCloseRefusalBody

type IssueCloseStateForTest = issueCloseState

type IssueConstraintsForTest = issueConstraints

const IssueContinuationSweepLimitForTest = issueContinuationSweepLimit

type IssueDecisionsForTest = issueDecisions

type IssueDesignGatesForTest = issueDesignGates

type IssueProposedForTest = issueProposed

type IssueRoleHolderForTest = issueRoleHolder

type IssueRoleHoldersForTest = issueRoleHolders

type LensFindingForTest = lensFinding

type LensInvokedForTest = lensInvoked

func NewNodeStateWriteForTest(f NodeStateWriteFieldsForTest) *nodeStateWrite {
	return &nodeStateWrite{allowed: f.Allowed, at: f.At, issue: f.Issue, state: f.State, target: f.Target, who: f.Who}
}

func NewStateTargetForTest(f graphkit.StateTargetFieldsForTest) *stateTarget {
	return &stateTarget{address: f.Address, end: f.End, kind: f.Kind}
}

type NodeStateWriteFieldsForTest struct {
	Allowed func(stored graphstore.Node) error
	At      time.Time
	Issue   string
	State   string
	Target  stateTarget
	Who     model.Actor
}

type NodeStateWrittenForTest = nodeStateWritten

type PointerWrittenForTest = pointerWritten

type PriorityReadAnswerForTest = priorityReadAnswer

var PriorityReadBatchForTest = priorityReadBatch

var PriorityReadQueryForTest = priorityReadQuery

const PriorityReadStatementTimeoutForTest = priorityReadStatementTimeout

type ProjectRankOrderAnswerForTest = projectRankOrderAnswer

const ReferencesClosureBoundForTest = referencesClosureBound

type RiskWrittenForTest = riskWritten

type RunReportReturnInputForTest = runReportReturnInput

func StateTargetAddressForTest(v *stateTarget) string { return v.address }

func StateTargetEndForTest(v *stateTarget) *graphkit.StoredEnd { return &v.end }

type StateTargetForTest = stateTarget

func StateTargetKindForTest(v *stateTarget) string { return v.kind }

var SweepIssueContinuationsForTest = SweepIssueContinuations

var WriteNodeStateForTest = writeNodeState

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AnyAdvancesFilterForTest = AnyAdvancesFilter

const DefaultListLimitForTest = DefaultListLimitForAPI

type IssueListPageV2ForTest = IssueListPageV2

func NewV2IssueListTextKeyForTest(f V2IssueListTextKeyFieldsForTest) *v2IssueListTextKey {
	return &v2IssueListTextKey{examined: f.Examined, filters: f.Filters, routes: f.Routes}
}

const NoAdvancesFilterForTest = NoAdvancesFilter

const PrioritySideDropForTest = prioritySideDrop

const PrioritySideKeepForTest = prioritySideKeep

const PrioritySideOfStatisticsForTest = prioritySideOfStatistics

type ReferenceLinkReadForTest = ReferenceLinkRead

type V2IssueFilterSetForTest = v2IssueFilterSet

type V2IssueListTextKeyFieldsForTest struct {
	Examined bool
	Filters  v2IssueFilterSet
	Routes   bool
}

var V2ReaderCutsForTest = v2ReaderCuts

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
