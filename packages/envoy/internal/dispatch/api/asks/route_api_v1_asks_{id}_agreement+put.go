package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/asks/{id}/agreement",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Mark the caller's agreement with the current answer, or remove the mark with agreed false. Use the event_id from GET /api/v1/me/answers as answer_event_id. Consecutive writes of the same answer share the first event's mark, and the response gives that original answer_event_id. An event outside the ask's answers yields 409 ANSWER_NOT_FOUND. A superseded answer yields 409 ANSWER_NOT_CURRENT. The through_token field shows the agent's session and, for a personal token, its stable token ID and name. An agent cannot change or remove a browser mark. A browser mark replaces an agent's mark and its agreed_at. A repeated mark by the same kind of maker keeps its first agreed_at. Each person reads and writes their own marks. Returns {ask_id, answer_event_id, agreed, agreed_at, through_token}.",
	Handler:     askRoute((*askroutes.Routes).PutAgreement),
	GoingExempt: "a person's own word that an answer given for them was right",
	WriteClass:  core.ScopeSessionForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: askroutes.AnswerAgreement{}, Request: askroutes.AnswerAgreementInput{},
	},
})
