//go:build testhooks

package issues

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CheckBlockRefForTest = CheckBlockRef

var ClosureBoundHitForTest = closureBoundHit

const CodeNodeGoneForTest = codeNodeGone

const CodeStateNotPermittedForTest = codeStateNotPermitted

const CodeVisibilityWiderThanParentForTest = codeVisibilityWiderThanParent

type ConstraintReadForTest = constraintRead

var DecisionEntriesReadForTest = decisionEntriesRead

type DecisionEntryForTest = decisionEntry

type DeliveryRankDecisionForTest = deliveryRankDecision

type DeliveryRankOrderRequestForTest = deliveryRankOrderRequest

type DeliveryRankRequestForTest = deliveryRankRequest

var EntryFactKindsForTest = entryFactKinds

var ErrClosureBudgetSpentForTest = errClosureBudgetSpent

var EveryIssueReadPartForTest = everyIssueReadPart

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

type IssueRoleHolderRecordForTest = issueRoleHolderRecord

type IssueRoleHoldersChangeForTest = issueRoleHoldersChange

type IssueRoleHoldersForTest = issueRoleHolders

var IssueSubscriberBaseForTest = issueSubscriberBase

type LensFindingForTest = lensFinding

type LensInvokedForTest = lensInvoked

func NewNodeStateWriteForTest(f NodeStateWriteFieldsForTest) *nodeStateWrite {
	return &nodeStateWrite{allowed: f.Allowed, at: f.At, issue: f.Issue, state: f.State, target: f.Target, who: f.Who}
}

func NewStateTargetForTest(f core.StateTargetFieldsForTest) *stateTarget {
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

func StateTargetEndForTest(v *stateTarget) *core.StoredEnd { return &v.end }

type StateTargetForTest = stateTarget

func StateTargetKindForTest(v *stateTarget) string { return v.kind }

var SweepIssueContinuationsForTest = SweepIssueContinuations

var WriteNodeStateForTest = writeNodeState
