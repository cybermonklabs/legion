package projectcalls

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordOutage joins an obligation to the project's Legion outage, or ends the outage.
var RecordOutage = routing.Declare(Operations, routing.Operation[OutageInput, OutageAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/projects/{key}/outages",
		Description: "Join an obligation to the project's Legion outage, or end the outage. Only the project's own proven daemon calls this, and a bearer that proves no session is 400 ACTOR_KIND. " +
			"Dispatch chooses the outage's assignee and issue. An effect that is sent twice counts once. " +
			"503 OUTAGE_NOT_READY writes nothing: it answers a join while the outage of another item is open, and an end whose join has not opened its issue, and the same write lands under its own key once the other has. " +
			"Where Dispatch asks for a grant to create issues, a join that opens the outage's issue needs the project in DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS. Without it the join is 403 ISSUE_CREATE_SCOPE_REQUIRED, writes nothing and releases its key. " +
			"An end closes the issue, so it is refused as any close of an issue is: 409 PARENT_STATUS_CONFLICT where the status of a parent or a child forbids it, " +
			"409 ISSUE_CHECKS_NOT_PASSING where the issue has a merged pull request and a check of its Verification document does not pass, and 503 ISSUE_CHECKS_UNREADABLE where such a check could not be read.",
	},
	Policy: routing.Policy{
		Resource: "outages", Kind: routing.KindComputation, Programs: []routing.Program{routing.LegionDaemon},
		SharedKeysOf: "POST /api/v2/projects/{key}/legion-outages",
		Caller:       routing.Caller{Kind: routing.CallerProjectDaemon},
		Sight:        routing.SightPath, FullMembersOnly: true,
		OwnerRules: []ownerrule.Rule{store.OwnerJudgesChecks},
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathProject, ProjectScopedCallers: true,
		NoCommand: "The Legion daemon writes this operation from its durable outbox.",
		Refusals: []apicode.Refusal{
			undeclaredKey, valueInvalid, projectMissing, projectNotCovered,
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.ProjectInputInvalid, Code: apicode.InvalidProject},
			{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict},
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.OutageNotYet, Code: apicode.OutageNotReady},
			{Condition: apicode.RequestKeyReused, Code: apicode.KeyReused},
			{Condition: apicode.OutageCallerProvesNoSession, Code: apicode.ActorKind},
			{Condition: apicode.ParentStatusRuleBroken, Code: apicode.ParentStatusConflict},
			{Condition: apicode.OutageIssueWithoutGrant, Code: apicode.IssueCreateScopeRequired},
			{Condition: apicode.LegionOutageInputInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.BodyHoldsDecisionBlock, Code: apicode.DecisionBlockInBody},
			{Condition: apicode.LegionOutageEndedAgain, Code: apicode.IssueClosed},
			{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			{Condition: apicode.BodyTooLarge, Code: apicode.CapExceededTooLarge},
			{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
			{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.NotFound},
			{Condition: apicode.SelectedPlanMalformed, Code: apicode.InvalidMarkdown},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
			{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
		},
	},
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{
		{Status: http.StatusConflict, Body: issues.ParentStatusConflictBody{}},
		{Status: http.StatusConflict, Body: apirefusal.ErrorBody{}},
		{Status: http.StatusServiceUnavailable, Body: apirefusal.ErrorBody{}},
	}},
})

type OutageInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body LegionOutageInput
}

type OutageAnswer struct {
	Body legion.LegionOutageRecord
}

// LegionOutageInput is a join, which names an obligation and its last start error, or an end, which names
// neither. Item numbers the outage and Effect the write.
type LegionOutageInput struct {
	Action    string `json:"action" required:"true"`
	Item      int64  `json:"item" required:"true"`
	Effect    int64  `json:"effect" required:"true"`
	Kind      string `json:"kind"`
	Subject   string `json:"subject"`
	Episode   int64  `json:"episode"`
	LastError string `json:"last_error"`
}
