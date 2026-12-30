//go:build testhooks

package access

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type BroadcastForTest = broadcast

type DispatchUserForTest = dispatchUser

type ListUsersResponseForTest = listUsersResponse

var LoadTreeIssuesForTest = loadTreeIssues

const MyReplyKindAgentForTest = myReplyKindAgent

const PriorityBacklogListTermForTest = priorityBacklogListTerm

const PriorityChangedQuoteMaxForTest = priorityChangedQuoteMax

const PriorityClosedWindowForTest = priorityClosedWindow

var PriorityFaultResolveForTest = priorityFault.resolve

const PriorityFaultRowsForTest = priorityFaultRows

var PriorityFromForTest = priorityFrom

var PriorityIDFromTitleForTest = priorityIDFromTitle

const PriorityIDMaxForTest = priorityIDMax

var PriorityIDRefusalForTest = priorityIDRefusal

var PriorityInFlightStatusesForTest = priorityInFlightStatuses

const PriorityNewestEventTermForTest = priorityNewestEventTerm

const PriorityNoneWrittenForTest = priorityNoneWritten

var PriorityProjectFilterForTest = priorityProjectFilter

var PriorityProjectFilterOnForTest = priorityProjectFilterOn

var PriorityReadAnswerFillForTest = priorityReadAnswer.fill

func PriorityReadAnswerNewestForTest(v *priorityReadAnswer) []priorityNewestEvent { return v.newest }

func PriorityReadAnswerParkedForTest(v *priorityReadAnswer) priorityFault { return v.parked }

var PriorityReadAnswerTargetsForTest = (*priorityReadAnswer).targets

var PriorityReadSelectForTest = priorityReadSelect

var PrioritySummaryQueryForTest = prioritySummaryQuery

const ProjectListQueryForTest = projectListQuery

type PutNewIssueSettingsInputForTest = putNewIssueSettingsInput

var ZeroPriorityStatusCountsForTest = zeroPriorityStatusCounts
