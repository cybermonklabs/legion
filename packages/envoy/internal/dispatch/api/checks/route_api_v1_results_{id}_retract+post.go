package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostV1ResultsIdRetract = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/results/{id}/retract",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	OwnerRules:  []ownerrule.Rule{store.OwnerJudgesChecks},
	Description: "Retract one recorded result, with the reason it is wrong: {reason, actor?}. {id} is the result's own id. The retraction is a record of its own: the result is neither updated nor deleted, and both records stay readable with the reason and the actor who wrote it. No surface counts a retracted result as evidence. Three callers are admitted and every other is 403 RETRACTION_FORBIDDEN: the session that recorded the result, a session holding the Dispatch claim of the issue the result was recorded on, and a caller whose credential carries a person, which is a personal token or a signed-in person's own session. A closed issue and a check of any when are retracted here, which is what recording refuses. A blank reason is 400 RETRACTION_INPUT, a result a retraction already stands against is 409 RESULT_RETRACTED, and an id no result has is 404 RESULT_NOT_FOUND. So is, before every rule above, a result whose recording issue's project or check issue's project the caller does not read, and a carried pass where the caller sees no earlier pass with the same words. The answer is the retraction: {result_id, reason, session, actor, created_at, event_seq}. It is appended as result.retracted on the check's issue.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).retractCheckResult(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPut, "/results/{id}/state"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Reason: "a check result id"},
	HidesRow:   missingResultV1,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.CheckResultRetraction{},
		Request: checkResultRetractionInput{},
	},
})
