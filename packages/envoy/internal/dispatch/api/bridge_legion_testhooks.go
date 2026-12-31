//go:build testhooks

package api

import (
	"sync"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DelegationBodyRefusalForTest = delegationBodyRefusal

var ServerPublishForTest = (*server).Publish

var ServerQueueApprovalReviewsForTest = (*server).QueueApprovalReviews

var ServerReadLegionBoardForTest = (*server).ReadLegionBoard

func ServerSlowWritesForTest(v *server) *sync.Map { return &v.Hooks.SlowWrites }

var AnswerLegionFenceForTest = answerLegionFence

const FenceCheckTransactionForTest = fenceCheckTransaction

type LegionFenceAnswerForTest = legionFenceAnswer

const LegionFenceChecksMetricForTest = legionFenceChecksMetric

const LegionFenceRaisesMetricForTest = legionFenceRaisesMetric

const LegionFenceRefusedMessageForTest = legionFenceRefusedMessage

var ParseLegionEpochForTest = parseLegionEpoch

const RaiseOutcomeBusyForTest = raiseOutcomeBusy

const RaiseOutcomeInputForTest = raiseOutcomeInput

const RaiseOutcomeNotCheckedForTest = raiseOutcomeNotChecked

const RaiseOutcomeRaisedForTest = raiseOutcomeRaised

const RaiseOutcomeUnchangedForTest = raiseOutcomeUnchanged

var ServerRouteLayersForTest = (*server).routeLayers
