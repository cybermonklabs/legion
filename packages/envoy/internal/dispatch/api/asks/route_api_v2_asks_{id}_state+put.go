package asks

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{
			Arms: []goingapi.Arm{
				{Value: "answered", Example: "my answer to the hosting question is AWS", Own: goingapi.OwnAnswer, Row: "Answer"}, {Value: "declined", Example: "I will not answer the ask about vendor pricing", Own: goingapi.OwnAnswer, Row: "Decline"},
				{Value: "resolved", Example: "the question about the budget is settled now", Row: "Resolve"}, {Value: "retracted", Example: "take back my question about the launch date", Row: "Withdraw"},
			},
			Words: map[string]string{"text": "answer"},
			Copied: goingapi.Copied{Read: "GET /asks/{id}", Members: map[string]string{"expected_edited_at": "edited_at", "expected_answer_at": "answer.at"},
				Options: "selected", Labels: "options.label", Rest: "text"},
		},

		Method: http.MethodPut, Pattern: "/asks/{id}/state", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Move an ask to a state, its body by state. state: answered" +
			" answers it, which needs the person scope, and the approve scope for an approval request: " +
			"expected_edited_at is the edited_at of the wording answered, null for one never edited (absent is 400 " +
			"ASK_REVISION_REQUIRED, one the ask has moved past 409 ASK_EDITED), and a change of the current answer by the " +
			"person who gave it names that answer's at in expected_answer_at (another person's change is 403 NOT_ANSWERER, " +
			"one the answer has moved past 409 ASK_ANSWER_CHANGED, an approval's 409 ASK_APPROVAL_REVIEW). The answer's " +
			"ask.answered event also reaches each agent and role its text names, recorded on the event as named_targets: " +
			"a reference inside code names nobody, and an approve-only token's answer names nobody. " +
			issuekit.ProjectNamesDescription + issuekit.LimitedLinkMentionDescription + "state: resolved " +
			"or retracted closes it without an answer, a bearer naming its session in actor: an approval request only by " +
			"the session that asked for it or a credential holding the person scope (any other session is 403 NOT_AUTHOR), " +
			"and any other ask by any caller. " +
			"state: declined declines it, which needs the person scope: the reason stands beside the words " +
			"Dispatch writes for the asking agent, and an approval request is 409 ASK_NOT_DECLINABLE. " +
			"A decline's expected_edited_at, where the body sends it, is the edited_at of the wording declined, as GET " +
			"/api/v2/asks/{id} reads it, or null for one never edited: an open ask that has moved past it is 409 " +
			"ASK_EDITED and stays open, a decline that leaves it out declines the wording the ask holds, and a repeat of " +
			"the person's own decline is not compared with it. A block ask's block " +
			"records the state too. A body equal to the ask's present state and fields, from the caller who set them, " +
			"answers 200 and writes nothing; any other first answer to an answered ask, and a resolve, a retraction or a " +
			"decline of one, is 409 ASK_ANSWERED, and a resolved ask 409 ASK_RESOLVED. An approve-only token (the secrets broker's " +
			"proxy for a person's approvals) may send state answered of an approval request and no other declared " +
			"state: its answer of any other ask, a saved answer under an Idempotency-Key and a repeat of the person's " +
			"own answer included, and each other state this route declares (resolved, retracted, declined) are 403 " +
			"APPROVE_ONLY_TOKEN. A token the secrets broker minted for a person's pod acts for its person but makes " +
			"none of the person's decisions: its state answered or declined, and its state resolved or retracted of an " +
			"approval request another session asked for, are 403 PERSON_POD_TOKEN, and write nothing. " +
			"Answers the ask as GET /api/v2/asks/{id} reads it; an Approve of an approval request is 409 SPEC_FORM when " +
			"a text of a covered document breaks the form of The Spec (DISPATCH_SPEC_ROOTS), its body naming each text " +
			"and its rule; " +
			"400 STATE_INVALID for a state it does not declare, 400 INVALID_ANSWER, REASON_REQUIRED (an approval's Request " +
			"changes with no text), INVALID_RESOLUTION or CAP_EXCEEDED for a body its " +
			"state refuses, 409 ISSUE_CLOSED on a closed issue. 404 ASK_NOT_FOUND for an id no ask has and, before " +
			"every rule over what the stored ask holds, for an ask the caller may not read: one of a project it does " +
			"not read, or of an agent's conversation that the conversation's rule does not let it read.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().PutStateV2(w, r, core.V2BodyArm(r))
		},
		Resource: "state", Kind: routing.KindState,
		Body: routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
			"answered":  reflect.TypeFor[askroutes.AnswerAskStateInput](),
			"resolved":  reflect.TypeFor[askroutes.ResolveAskStateInput](),
			"retracted": reflect.TypeFor[askroutes.ResolveAskStateInput](),
			"declined":  reflect.TypeFor[askroutes.DeclineAskStateInput](),
		}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: displaymodel.AskWriteV2{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.SpecFormError{}}},
		},
		Authorities: []routing.AuthorityRule{askAnsweredAuthority, askDeclinedAuthority},
		ApproveOnly: true, ApproveStates: []string{"answered"}, ApproveApprovalAsks: true,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathAsk, HidesRow: missingAskV2,
		IDs: v2AskIDs(),
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.AskMissingRefusal, core.NotAuthorRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal,
			core.ValuePastBoundRefusal, askBlockMissingRefusal, core.DocumentPastSizeBoundRefusal,
			apicode.Refusal{Condition: apicode.AskAnsweredBefore, Code: apicode.AskAnswered},
			apicode.Refusal{Condition: apicode.AnsweredFirstByAnother, Code: apicode.AskClosed},
			apicode.Refusal{Condition: apicode.AskResolvedBefore, Code: apicode.AskResolved},
			apicode.Refusal{Condition: apicode.AnswerMoved, Code: apicode.AskAnswerChanged},
			apicode.Refusal{Condition: apicode.ApprovalAnsweredBefore, Code: apicode.AskApprovalReview},
			apicode.Refusal{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			apicode.Refusal{Condition: apicode.ApprovalDeclined, Code: apicode.AskNotDeclinable},
			apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.AskRevisionRequired},
			apicode.Refusal{Condition: apicode.PersonPodDecision, Code: apicode.PersonPodToken},
			apicode.Refusal{Condition: apicode.AnswerInvalid, Code: apicode.InvalidAnswer},
			apicode.Refusal{Condition: apicode.ResolutionInvalid, Code: apicode.InvalidResolution},
			apicode.Refusal{Condition: apicode.NotTheAnswerer, Code: apicode.NotAnswerer},
			core.ReasonMissingRefusal,
			documentkit.SpecFormBrokenRefusal,
			apicode.Refusal{Condition: apicode.ApprovalAnswerWithoutApproveScope, Code: apicode.OAuthScopeRequired},
		)...),
	}
})
