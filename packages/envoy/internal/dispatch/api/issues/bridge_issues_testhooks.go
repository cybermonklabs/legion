//go:build testhooks

package issues

import (
	"net/http"

	apicontext "context"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

<<<<<<< HEAD
var AppendActorJSONForTest = appendActorJSON

type CreatePriorityInputForTest = createPriorityInput

const DefaultIssueStreamBlockCapForTest = defaultIssueStreamBlockCap

const DefaultIssueStreamBlockSizeForTest = defaultIssueStreamBlockSize

const DefaultIssueStreamRunForTest = defaultIssueStreamRun

func EncodeIssuesForTest(ctx apicontext.Context, origins *core.StreamOrigins, issues []displaymodel.IssueSummary) ([]byte, error) {
	stream := &IssueStream{origins: origins}
	err := stream.encode(ctx, nil, issues, true)
	return stream.encoder.out, err
}

type DecisionReadingForTest = decisionReading

func EntryJSONErrForTest(v *entryJSON) error { return v.err }

=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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

const IssueCommentCountStatementForTest = issueCommentCountStatement

const IssueGatedStepsStatementForTest = issueGatedStepsStatement

const IssueMapWalkBoundForTest = IssueMapWalkBound

type IssuePageFieldsForTest struct {
	Limit  int
	Offset int
}

type IssuePullRequestV2ForTest = issuePullRequestV2

<<<<<<< HEAD
var IssueRowsQueryForTest = issueRowsQuery

var IssueRunFillForTest = (*issueRun).fill

func IssueRunPartsForTest(v *issueRun) [][issueFactCount]IssueFactRows { return v.parts }

var IssueRunQueueForTest = (*issueRun).queue

type IssueStatusWriteInputForTest = issueStatusWriteInput

const IssueStreamCursorForTest = issueStreamCursor

func IssueStreamKeyedForTest(v *IssueStream) *issueRun { return &v.keyed }

var IssueStreamNextForTest = (*IssueStream).next

const IssueStreamPlanSettingsForTest = issueStreamPlanSettings

func IssueStreamReadForTest(v *IssueStream) int { return v.read }

func IssueStreamReaderForTest(v *IssueStream) *IssueBlock { return v.Reader }

var IssueSummaryJoinsForTest = issueSummaryJoins

=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
type IssueTreeTextSourceFieldsForTest struct{ Trees bool }

func NewIssueTreeTextSourceForTest(f IssueTreeTextSourceFieldsForTest) *IssueTreeTextSource {
	return &IssueTreeTextSource{Trees: f.Trees}
}

type IssueTreeQueryForTest = IssueTreeQuery

const MaxRoleHolderSessionBytesForTest = maxRoleHolderSessionBytes

func NewStatusChangeRunForTest(f StatusChangeRunFieldsForTest) *StatusChangeRun {
	return &StatusChangeRun{CallerName: f.CallerName, Key: f.Key, Moved: f.Moved, Resumed: f.Resumed}
}

var ParseIssueTreeQueryForTest = ParseIssueTreeQuery

<<<<<<< HEAD
var ParseRouteStatusFilterForTest = parseRouteStatusFilter

type PatchPriorityInputForTest = patchPriorityInput

=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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

var ServerPublishPendingRankOrderForTest = (*Server).publishPendingRankOrder

var ServerPublishPendingRankOrdersForTest = (*Server).publishPendingRankOrders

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
