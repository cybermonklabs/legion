//go:build testhooks

package requestkit

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerLegionFenceForTest = answerLegionFence

const FenceCheckTransactionForTest = FenceCheckTransaction

type LegionFenceAnswerForTest = LegionFenceAnswer

const LegionFenceChecksMetricForTest = legionFenceChecksMetric

const LegionFenceRaisesMetricForTest = legionFenceRaisesMetric

const LegionFenceRefusedMessageForTest = LegionFenceRefusedMessage

var ParseLegionEpochForTest = ParseLegionEpoch

const RaiseOutcomeBusyForTest = raiseOutcomeBusy

const RaiseOutcomeInputForTest = raiseOutcomeInput

const RaiseOutcomeNotCheckedForTest = raiseOutcomeNotChecked

const RaiseOutcomeRaisedForTest = raiseOutcomeRaised

const RaiseOutcomeUnchangedForTest = raiseOutcomeUnchanged
