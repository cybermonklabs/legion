package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/asks/{id}/agreement", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Mark, or with agreed false take off, the caller's agreement with one answer of an ask, named by " +
			"answer_event_id, which GET /api/v2/me/answers carries on the answer's row. Only the answer the ask holds now " +
			"can be marked or unmarked: an event that records none of the ask's answers is 409 ANSWER_NOT_FOUND, and an " +
			"answer the ask no longer holds is 409 ANSWER_NOT_CURRENT. A mark records who made it: through_token names " +
			"the agent that made it, a personal token or a signed-in session (its session, and token_name for a personal " +
			"token), and a mark made in the browser carries none, so only a mark without through_token is the person's own " +
			"agreement. The person's browser mark is never lost to an agent: an agent's mark or unmark over it changes " +
			"nothing and answers that mark. The browser's mark over an agent's replaces the maker and agreed_at, and the " +
			"browser's unmark takes off any mark; a repeated mark by the same kind of maker keeps its first agreed_at. Each " +
			"person reads and writes their own marks alone. A body that lacks answer_event_id or agreed is 400 " +
			"INVALID_BODY. Needs the person scope. Answers {ask_id, answer_event_id, agreed, agreed_at, through_token}. " +
			"404 ASK_NOT_FOUND for an id no ask has and for an ask the caller may not read.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&server{Server: s}).askRoutes().PutAgreementV2(w, r, core.V2Body[askroutes.AnswerAgreementInput](r))
		},
		Resource: "agreement", Kind: core.KindStateForAPI,
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.AnswerAgreementInput{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: askroutes.AnswerAgreement{}},
		Scope:       core.ScopeSessionForAPI,
		HidesRow:    missingAskV2,
		IDs:         v2AskIDs(),
		GoingExempt: "a person's own word that an answer given for them was right",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.AskMissingRefusal,
			{Condition: apicode.AgreementInputInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.AgreementAnswerMissing, Code: apicode.AnswerNotFound},
			{Condition: apicode.AgreementAnswerReplaced, Code: apicode.AnswerNotCurrent},
		},
		RefusalForm: core.RefusalProblem,
	}
})
