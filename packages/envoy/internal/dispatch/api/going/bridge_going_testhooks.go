//go:build testhooks

package going

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

const GoingCallSlotsForTest = goingCallSlots

type GoingCancellationForTest = goingCancellation

type GoingCatalogueBodyForTest = goingCatalogueBody

type GoingContextInputForTest = goingContextInput

const GoingEventsAfterForTest = goingEventsAfter

var GoingHitOfForTest = goingHitOf

var GoingNamedIssuesForTest = goingNamedIssues

var GoingRowlessRunsForTest = goingRowlessRuns

var GoingRunIsTheCallersForTest = GoingRunIsTheCallers

var GoingRunStateOfForTest = goingRunStateOf

type GoingRunWithPlanForTest = goingRunWithPlan

var GoingRunsPastTheHourForTest = goingRunsPastTheHour

const GoingStreamPollForTest = goingStreamPoll

var GoingToolsLeftOutForTest = GoingToolsLeftOut

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReleaseShortCardForTest = releaseShortCard
