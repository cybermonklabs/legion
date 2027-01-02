//go:build testhooks

package issues

import (
	"net/http"

	apicontext "context"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DecisionReadingForTest = decisionReading

type EntryJSONFieldsForTest struct {
	Out []byte
}

type HandoffBodyForTest = handoffBody

type HandoffV2ForTest = handoffV2

var IssueBlocksStatementAtCutForTest = issueBlocksStatementAtCut

var IssueBlocksStatementForTest = issueBlocksSelect(`issue_links where target_key = $1 and kind = 'blocked_by'`)

var IssueChildrenStatementAtCutForTest = issueChildrenStatementAtCut

var IssueChildrenStatementForTest = issueChildrenStatement

var SeenIssueChildrenStatementForTest = seenIssueChildrenStatement

type IssueCollaboratorsForTest = issueCollaborators

const IssueCommentCountStatementForTest = issueCommentCountStatement

const IssueGatedStepsStatementForTest = issueGatedStepsStatement

type IssueMapArrowForTest = issueMapArrow

type IssueMapCardFieldsForTest struct {
	IssueMapHead issueMapHead
}

type IssueMapCardForTest = issueMapCard

type IssueMapHeadForTest = issueMapHead

type IssueMapLaneForTest = issueMapLane

type IssueMapLinkForTest = issueMapLink

type IssueMapNodeForTest = issueMapNode

type IssueMapOutsideForTest = issueMapOutside

type IssueMapOutsideIssueForTest = issueMapOutsideIssue

var IssueMapPrioritiesStatementForTest = issueMapPrioritiesStatement

type IssueMapResponseForTest = issueMapResponse

type IssueMapTooLargeForTest = issueMapTooLarge

const IssueMapWalkBoundForTest = IssueMapWalkBound

var IssueMapWalkStatementForTest = issueMapWalkStatement

type IssuePageFieldsForTest struct {
	Limit  int
	Offset int
}

type IssuePullRequestV2ForTest = issuePullRequestV2

type IssueTreeTextSourceFieldsForTest struct{ Trees bool }

func NewIssueTreeTextSourceForTest(f IssueTreeTextSourceFieldsForTest) *IssueTreeTextSource {
	return &IssueTreeTextSource{Trees: f.Trees}
}

type IssueTreeQueryForTest = IssueTreeQuery

var LayoutIssueMapForTest = layoutIssueMap

const MaxRoleHolderSessionBytesForTest = maxRoleHolderSessionBytes

func NewIssueMapCardForTest(f IssueMapCardFieldsForTest) *issueMapCard {
	return &issueMapCard{issueMapHead: f.IssueMapHead}
}

func NewStatusChangeRunForTest(f StatusChangeRunFieldsForTest) *StatusChangeRun {
	return &StatusChangeRun{CallerName: f.CallerName, Key: f.Key, Moved: f.Moved, Resumed: f.Resumed}
}

var ParseIssueTreeQueryForTest = ParseIssueTreeQuery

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

type PutNewIssueSettingsInputForTest = putNewIssueSettingsInput

var ServerConfiguredNewIssueForTest = (*Server).configuredNewIssue

func ServerDeleteNewIssueSettingsFuncForTest(v *Server) func(w http.ResponseWriter, r *http.Request) {
	return v.deleteNewIssueSettings
}

type PendingRankOrderForTest = pendingRankOrder

var ServerReadPendingRankOrderForTest = (*Server).readPendingRankOrder

var ServerPublishRankOrderForTest = (*Server).publishRankOrder

var ServerPublishOwedRereadForTest = (*Server).publishOwedReread

func ServerPublishRankOrdersForTest(s *Server, ctx apicontext.Context) error {
	for {
		waiting, err := s.projectsAwaitingRankOrder(store.WithSystemWork(ctx))
		if err != nil || len(waiting) == 0 {
			return err
		}
		for _, project := range waiting {
			if err := s.serveRankOrder(ctx, project); err != nil {
				return err
			}
		}
	}
}

type StatusChangeRunFieldsForTest struct {
	CallerName string
	Key        string
	Moved      []core.StatusChangeMove
	Resumed    *core.StatusChangeRecovery
}

func StatusChangeRunMovedForTest(v *StatusChangeRun) []core.StatusChangeMove { return v.Moved }

var StatusChangeRunNamedCommentForTest = (*StatusChangeRun).NamedComment

func StatusChangeRunResumedForTest(v *StatusChangeRun) *core.StatusChangeRecovery { return v.Resumed }

var TreeCursorEncodeForTest = TreeCursor.Encode

type TreeCursorForTest = TreeCursor

var ZeroPriorityStatusCountsForTest = zeroPriorityStatusCounts

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BacklogMoveLateralForTest = BacklogMoveLateral

type IssueDetailForTest = IssueDetail

var IssueListOrderForTest = IssueListOrder

type IssuePullRequestForTest = IssuePullRequest

type IssueSummaryDocumentForTest = IssueSummaryDocument

type IssueSummaryForTest = IssueSummary

type TimelineTaskForTest = timelineTask

var PriorityBacklogStatusesForTest = PriorityBacklogStatuses

var ServerPrioritySideDropsForTest = func(s *core.Server, ctx apicontext.Context, levels []int16, none bool) bool {
	return Of(s).PrioritySideDrops(ctx, levels, none)
}

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
