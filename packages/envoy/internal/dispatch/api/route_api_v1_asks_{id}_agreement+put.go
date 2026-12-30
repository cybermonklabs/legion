package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/asks/{id}/agreement",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Mark the caller's agreement with the current answer, or remove the mark with agreed false. Use the event_id from GET /api/v1/me/answers as answer_event_id. Consecutive writes of the same answer share the first event's mark. The response gives that original answer_event_id. An event outside the ask's answers yields 409 ANSWER_NOT_FOUND. A superseded answer yields 409 ANSWER_NOT_CURRENT. If an agent made the mark, through_token names its session and, for a personal token, its token_name. Only the person can remove a browser mark. A browser mark replaces an agent's mark and its agreed_at. A repeated mark by the same kind of maker keeps its first agreed_at. Each person reads and writes their own marks. {ask_id, answer_event_id, agreed, agreed_at, through_token}.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).putAnswerAgreement(arg0, arg1)
	},
	GoingExempt: "a person's own word that an answer given for them was right",
	WriteClass:  core.ScopeSessionForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: answerAgreement{}, Request: answerAgreementInput{},
	},
})
