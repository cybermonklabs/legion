// Package assistantruns declares the operations on what a person or an agent asks the assistant in the
// command bar: a question, which it answers in seconds, or a run, which works on and can propose a plan
// of changes.
package assistantruns

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("assistantruns", routing.Policy{
	Resource: "assistant-runs", Key: "{id}", Versions: routing.OnlyV2,
})

var Create = routing.Declare(Operations, routing.Operation[CreateInput, Answer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/assistant-runs",
		DefaultStatus: http.StatusCreated,
		Description: fmt.Sprintf("Ask the assistant. kind question records a question of what Dispatch holds and answers it behind this answer, within %s. "+
			"It belongs to the credential that asked it, so a credential that names nobody gets 403 %s. "+
			"kind run queues a run of the caller's person, which can work for minutes and propose a plan of changes. Only the person's own sign-in or personal token starts one (403 %s), and no credential that names a project (403 %s). "+
			"words are at most %d characters without the space around them, and words of space alone are 400 %s, as is a member of the other kind. "+
			"GET /api/v2/assistant-runs/{id} gives the answer as it is written. "+
			"Once a project is private, a project or an issue that the caller doesn't see is 404 PROJECT_NOT_FOUND or ISSUE_NOT_FOUND, as is one that doesn't exist, and nothing is recorded. "+
			"A limited member is held to this while every project is public too.",
			contracts.GoingRunWindow, apicode.GoingAskerNamesNobody.Name(), apicode.RunNeedsPersonCredential.Name(), apicode.ProjectScopeDeployment.Name(), contracts.GoingWordsMax, apicode.GoingInput.Name()),
	},
	Policy: routing.Policy{
		Kind:   routing.KindCollection,
		Caller: routing.Caller{Kind: routing.CallerAuthor},
		Authorities: []routing.AuthorityRule{
			{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "kind"}, Value: KindRun,
				Caller: routing.Caller{Kind: routing.CallerPersonalCredential}, Scope: routing.ScopeDeployment},
		},
		Sight:      routing.SightFiltered,
		Scope:      routing.ScopeProjectInBody,
		OwnerRules: []ownerrule.Rule{ownerrule.ChecksRunLimits, ownerrule.RecordsRunGrant},
		KeptAnswer: routing.KeptAssistantStart,
		Refusals: []apicode.Refusal{
			undeclaredKey, valueMalformed, runMissing,
			{Condition: apicode.CredentialNamesNobody, Code: apicode.GoingAskerNamesNobody},
			{Condition: apicode.RunCredentialNotPersonal, Code: apicode.RunNeedsPersonCredential},
			{Condition: apicode.RunStartWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch},
			{Condition: apicode.GoingWordsBlank, Code: apicode.GoingInput},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.BodyProjectMalformed, Code: apicode.InvalidProject},
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.GoingRunPredecessorNotLatest, Code: apicode.GoingRunNotLatest},
			{Condition: apicode.GoingRunPredecessorNotEnded, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingRunQueueAtLimit, Code: apicode.GoingRunQueueFull},
		},
	},
})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, routing.JSONOrEvents[AssistantRun]]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/assistant-runs/{id}",
		Description: fmt.Sprintf("Read one of the caller's own questions or runs. With Accept: text/event-stream, the answer is its frames as they are written: "+
			"each has an id, an event name and JSON data, and Last-Event-ID gives those after one. "+
			"The stream of a question ends with the event %s or %s, and that of a run when the run ends or after five minutes with no frame. Both end early once the credential that opened them no longer stands. "+
			"Once a comment or a message whose text a question's answer was made from is deleted, its stream gives the error %s alone. "+
			"A question goes to the credential that asked it, and a run to its person with the person scope. A read-only or delegated credential reads runs alone. "+
			"Every other id is 404 %s, in the same words for a question and a run. "+
			"While a project is private, a run goes to its person's own sign-in and the personal token that asked it, and a question or a run only to a caller who sees every project that it names or was given something of. "+
			"A limited member is held to this while every project is public too.",
			contracts.GoingEventEnd, contracts.GoingEventError, contracts.GoingErrorAnswerWithdrawn, apicode.GoingRunNotFound.Name()),
	},
	Policy: routing.Policy{
		Kind:   routing.KindItem,
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightOwn,
		IDs:    ownID,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory,
			WriteNote: "Writes nothing for a run or for a read-only or delegated credential. The stream of a question that has no ending stores one in going_events, unless another writer did: " +
				"the error of its deadline once it is a second past its ends_at, and the error of its withdrawal once a comment or a message that its answer was made from is deleted or the caller no longer sees what it was made from."},
		Refusals: []apicode.Refusal{
			undeclaredKey, valueMalformed, runMissing,
			{Condition: apicode.GoingStreamsFull, Code: apicode.GoingRunReadersFull},
		},
	},
	Answers: routing.AnswerForm{OpaqueContentTypes: []string{routing.EventStreamType}},
})

var Change = routing.Declare(Operations, routing.Operation[ChangeInput, Answer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/assistant-runs/{id}",
		Description: "End one of the caller's own. state withdrawn takes back a question, with the credential that asked it, and reason superseded says that a newer one replaces it. " +
			"state stopped stops a run and releases what it holds, with a credential of its person that has the person scope and is bound to no project. " +
			"One that has ended stays as it is. An id of the other kind is 404 " + apicode.GoingRunNotFound.Name() + ", as is each id that GET does not give the caller.",
	},
	Policy: routing.Policy{
		Kind:   routing.KindItem,
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Authorities: append(routing.AnyoneChanges("reason"),
			routing.AuthorityRule{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "state"}, Value: StateStopped,
				Scopes: routing.Scopes{model.ScopePerson}, Scope: routing.ScopeDeployment},
			routing.AuthorityRule{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "state"}, Value: StateWithdrawn, Anyone: true},
		),
		Sight:      routing.SightOwn,
		IDs:        ownID,
		Scope:      routing.ScopeSession,
		KeptAnswer: routing.KeptAssistantEnd,
		Refusals: []apicode.Refusal{
			undeclaredKey, valueMalformed, runMissing,
			{Condition: apicode.GoingCancelReasonInvalid, Code: apicode.InvalidBody},
		},
	},
})

var ReviewPlan = routing.Declare(Operations, routing.Operation[ReviewPlanInput, PlanAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/assistant-runs/{id}/plan-review",
		Description: "Approve or reject the displayed version of the plan of the caller's own run, in the browser where its person is signed in. " +
			"Approval carries out only the rows that are sent with tick true, and skips each row that needs one left out. " +
			"Where a value changed since, the run waits for another review.",
	},
	Policy: routing.Policy{
		Resource:   "plan-review",
		Kind:       routing.KindSingleton,
		Caller:     routing.Caller{Kind: routing.CallerSignInApprove},
		Sight:      routing.SightOwn,
		IDs:        ownID,
		Scope:      routing.ScopeDeployment,
		OwnerRules: []ownerrule.Rule{ownerrule.ReadsRunGrant},
		Refusals: []apicode.Refusal{
			undeclaredKey, valueMalformed, runMissing, planMalformed, planChanged, signInRequired,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound},
			{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout},
			{Condition: apicode.CommitPastBound, Code: apicode.TransactionOutcomeUnknown},
			documentServiceDown,
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
			{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
		},
	},
})

var Reverse = routing.Declare(Operations, routing.Operation[ReverseInput, ReversalAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/assistant-runs/{id}/reversal",
		Description: "Undo what the caller's own ended run changed, in the browser where its person is signed in. The request has no body. " +
			"A field that somebody else wrote since stays as it is, and the answer names it. A repeat goes on with the rows that are left.",
	},
	Policy: routing.Policy{
		Resource: "reversal",
		Kind:     routing.KindSingleton,
		Caller:   routing.Caller{Kind: routing.CallerSignInPerson},
		Sight:    routing.SightOwn,
		IDs:      ownID,
		Scope:    routing.ScopeDeployment,
		Resumes:  true,
		Refusals: []apicode.Refusal{
			undeclaredKey, valueMalformed, runMissing, planMalformed, planChanged, signInRequired, documentServiceDown,
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.GoingReversalBeforeEnd, Code: apicode.GoingRunNotEnded},
			{Condition: apicode.GoingReversalMetAnotherWrite, Code: apicode.WriteConflict},
			{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict},
		},
	},
})

var (
	ownID = &routing.IDRoute{Reason: "a whole id alone, which the handler reads only for the caller whose it is"}

	undeclaredKey       = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	valueMalformed      = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	runMissing          = apicode.Refusal{Condition: apicode.GoingRunMissing, Code: apicode.GoingRunNotFound}
	planMalformed       = apicode.Refusal{Condition: apicode.GoingPlanReviewMalformed, Code: apicode.GoingPlanReviewInput}
	planChanged         = apicode.Refusal{Condition: apicode.GoingPlanReviewChanged, Code: apicode.GoingPlanChanged}
	signInRequired      = apicode.Refusal{Condition: apicode.GoingPlanSignInRequired, Code: apicode.OAuthScopeRequired}
	documentServiceDown = apicode.Refusal{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable}
)
