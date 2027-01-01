//go:build testhooks

package going

import (
	apicontext "context"
	pgx "github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"time"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

const GoingCallSlotsForTest = goingCallSlots

type GoingCancellationForTest = goingCancellation

type GoingContextInputForTest = goingContextInput

const GoingEventsAfterForTest = goingEventsAfter

var GoingHitOfForTest = goingHitOf

var GoingNamedIssuesForTest = goingNamedIssues

var GoingRunIsTheCallersForTest = GoingRunIsTheCallers

var GoingRunStateOfForTest = goingRunStateOf

type GoingRunWithPlanForTest = goingRunWithPlan

const GoingRunsPastTheHourForTest = goingRunsPastTheHour

const GoingStreamPollForTest = goingStreamPoll

var GoingToolsLeftOutForTest = GoingToolsLeftOut

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

var ReleaseShortCardForTest = releaseShortCard

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentFrameCodesForTest = agentFrameCodes

var AgentListenerClaimChangeForTest = (*AgentListener).claimChange

var AgentListenerClaimForTest = (*AgentListener).claim

var AgentListenerClaimOneForTest = (*AgentListener).claimOne

func AgentListenerDecisionTimeForTest(v *AgentListener) *time.Duration { return &v.decisionTime }

var AgentListenerHoldChangeForTest = (*AgentListener).holdChange

var AgentListenerPlanChangesForTest = (*AgentListener).planChanges

func AgentListenerRowTimeForTest(v *AgentListener) *time.Duration { return &v.rowTime }

var AgentListenerWorkChangeForTest = (*AgentListener).workChange

var AgentListenerServeReadForTest = (*AgentListener).serveRead

var ServerSerializeGoingWritesForTest = func(s *core.Server, ctx apicontext.Context, id string) (pgx.Tx, error) {
	return Of(s).serializeGoingWrites(ctx, id)
}

var ChangeEndingForTest = changeEnding

const ChangeOnlyReplyForTest = changeOnlyReply

type ChangeWorkFieldsForTest struct {
	A   *AgentListener
	Run agentwire.ClaimedRun
}

var ChangeWorkReadForTest = (*changeWork).read

var ChangeWorkReplyForTest = (*changeWork).reply

var GoingCLIOnlyForTest = GoingCLIOnly

func GoingAnswerItemsErrForTest(v *goingAnswerItems) error { return v.err }

const GoingCallTimeForTest = GoingCallTime

type GoingGrantEndedForTest = GoingGrantEnded

const GoingGrantSessionEndedForTest = goingGrantSessionEnded

const GoingGrantSignInExpiredForTest = goingGrantSignInExpired

var GoingOneOfArgumentsForTest = goingOneOfArguments

const GoingReplyFrameForTest = goingReplyFrame

var GoingRequestBodyForTest = GoingRequestBody

type GoingRosterForTest = goingRoster

const GoingRowRefusedWordsForTest = goingRowRefusedWords

func NewChangeWorkForTest(f ChangeWorkFieldsForTest) *changeWork {
	return &changeWork{a: f.A, run: f.Run}
}

var ServerChangePlannerForTest = func(s *core.Server, ctx apicontext.Context) *AgentListener { return Of(s).changePlanner(ctx) }

var ServerConfirmGoingApprovalForTest = func(s *core.Server, ctx apicontext.Context, q core.Queryer, run string, plan int, login string) error {
	return Of(s).confirmGoingApproval(ctx, q, run, plan, login)
}

var ServerGoingRowCheckRefusalForTest = func(s *core.Server, run string, reason string, err error) *apirefusal.AgentRefusal {
	return Of(s).goingRowCheckRefusal(run, reason, err)
}

func NewPlanBackendForTest(f PlanBackendFieldsForTest) *PlanBackend {
	return &PlanBackend{writer: f.Writer, Holders: f.Holders}
}

func NewPlanHolderForTest(f issuekit.PlanHolderFieldsForTest) *PlanHolder {
	return &PlanHolder{judged: f.Judged, err: f.Err}
}

var PlanBackendClaimPermittedForTest = (*PlanBackend).claimPermitted

type PlanBackendFieldsForTest struct {
	Writer  core.IssueWriter
	Holders map[string]PlanHolder
}

type GoingRunResultsFieldsForTest struct {
	Blocks      []any
	Read, Drawn bool
}

// GoingStoredAnswerForTest is goingStoredAnswer for a run whose results are f and an answer that
// names no item.
func GoingStoredAnswerForTest(text string, f GoingRunResultsFieldsForTest) (string, error) {
	return goingStoredAnswer(text, &goingRunResults{blocks: f.Blocks, read: f.Read, drawn: f.Drawn}, &goingAnswerItems{})
}

func NewGoingAnswerItemsForTest(f core.GoingAnswerItemsFieldsForTest) *goingAnswerItems {
	return &goingAnswerItems{ctx: f.Ctx, q: f.Q, reader: f.Reader, sees: f.Sees}
}

var PlanBackendAskForTest = (*PlanBackend).ask

var ServerKeepUnchangedGoingUndoForTest = (*Server).keepUnchangedGoingUndo
