package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/asks/{id}/agreement",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightPath,
	Description: "Mark the caller's agreement with the current answer, or remove the mark with agreed false. Use the event_id from GET /api/v1/me/answers as answer_event_id. Consecutive writes of the same answer share the first event's mark. The response gives that original answer_event_id. An event outside the ask's answers yields 409 ANSWER_NOT_FOUND. A superseded answer yields 409 ANSWER_NOT_CURRENT. If an agent made the mark, through_token names its session and, for a personal token, its token_name. Only the person can remove a browser mark. A browser mark replaces an agent's mark and its agreed_at. A repeated mark by the same kind of maker keeps its first agreed_at. Each person reads and writes their own marks. {ask_id, answer_event_id, agreed, agreed_at, through_token}.",
	Handler:     (*server).putAnswerAgreement,
	GoingExempt: "a person's own word that an answer given for them was right",
	WriteClass:  scopeSession,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: answerAgreement{}, Request: answerAgreementInput{},
	},
})
