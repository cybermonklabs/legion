//go:build testhooks

package going

import "slices"

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

type GoingApprovalModeForTest = goingApprovalMode

const GoingCallSlotsForTest = goingCallSlots

var GoingCancelEndingsForTest = goingCancelEndings

const GoingCancelStoppedForTest = goingCancelStopped

type GoingCancellationForTest = goingCancellation

type GoingCapabilityForTest = goingCapability

type GoingContextInputForTest = goingContextInput

type GoingConversationForTest = goingConversation

type GoingConversationReadForTest = goingConversationRead

func GoingConversationReadGoingConversationForTest(v *goingConversationRead) goingConversation {
	return v.goingConversation
}

const GoingEventsAfterForTest = goingEventsAfter

var GoingHitOfForTest = goingHitOf

var GoingLaterWriterAmongForTest = goingLaterWriterAmong

type GoingLineForTest = goingLine

type GoingLineInputForTest = goingLineInput

var GoingNamedIssuesForTest = goingNamedIssues

const GoingPlannerDecisionTimeForTest = goingPlannerDecisionTime

var GoingRowlessRunsForTest = goingRowlessRuns

var GoingRunIsTheCallersForTest = GoingRunIsTheCallers

const GoingRunLeaseForTest = goingRunLease

var GoingRunStateOfForTest = goingRunStateOf

type GoingRunWithPlanForTest = goingRunWithPlan

var GoingRunsPastTheHourForTest = goingRunsPastTheHour

const GoingSentNotUndoneWordsForTest = goingSentNotUndoneWords

const GoingMadeNotUndoneWordsForTest = goingMadeNotUndoneWords

const GoingKeptNotUndoneWordsForTest = goingKeptNotUndoneWords

const GoingStreamPollForTest = goingStreamPoll

var GoingToolsLeftOutForTest = GoingToolsLeftOut

func GoingUnwrittenKindsForTest() []string { return slices.Clone(goingUnwrittenKinds) }

var KeptGoingFieldForTest = keptGoingField

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReleaseShortCardForTest = releaseShortCard

var ServerCancelGoingRunForTest = (*Server).cancelGoingRun

var ServerReadFirstLineForTest = (*Server).readFirstLine
