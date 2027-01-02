package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var rewriteInstructionsRefusal = apicode.Refusal{Condition: apicode.RewriteInstructionsOverBound, Code: apicode.RewriteInstructionsTooLong}

var instructedRewriteBodyRefusal = apicode.Refusal{Condition: apicode.RewriteInstructionsBodyInvalid, Code: apicode.InvalidJSON}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/instructed-rewrites", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Going: goingapi.Declared{LeftOut: "PUT /api/v2/asks/{id}/rewrite makes the same change, and one act takes one name"},
		Description: "PUT /api/v2/asks/{id}/rewrite takes the place of this route. Rewrite an open question for its reader with the person's own instructions, {instructions}, which " +
			"the rewrite follows within the rules of what a rewrite keeps; it is POST /asks/{id}/rewrites in every other way, " +
			"and answers as it does: 202 at once with {ask_id, started, rewrite}. The body is optional: no body, {} and " +
			"instructions of white space alone rewrite with none. A member the body does not declare is 400 INVALID_JSON " +
			"naming it, and instructions of null 400 INVALID_JSON, before the ask is read. More than " +
			core.RouteDescriptionNumbers.Sprintf("%d", askroutes.MaxInstructions) + " characters, counted as code points once the " +
			"white space at both ends is trimmed, is 400 REWRITE_INSTRUCTIONS_TOO_LONG before any run starts. A run's " +
			"instructions are its rewrite's instructions in every ask read, and the reason of its applied rewrite's " +
			"ask.edited; a run with instructions that a rule of what a rewrite keeps stopped has a reason that starts " +
			"with that rule, and the applied rewrite of a run whose model kept such a rule against the instructions has " +
			"that rule's sentence as its reason in every ask read. A request while a run of the ask runs starts none " +
			"(started false) and gets that run's result, whose instructions may be another request's or none. Each " +
			"request is recorded rewrite_requested once, but one answered 503 WRITE_CONFLICT is not. A question that is not open is 409 ASK_NOT_OPEN, an approval request " +
			"409 ASK_KIND_FIXED, and an id no ask has 404 NOT_FOUND, as is an ask of a project the caller does not " +
			"read. An ask held in, anchored to or owned by a deleted " +
			"document is 410 ARTIFACT_DELETED, naming who deleted it and when, before any model call. It needs the person " +
			"scope, and with no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*) it is 503 " +
			"REWRITE_NO_MODEL. A Dispatch-Test-Model header is 400 TEST_MODEL_REFUSED: a deployment serves no test " +
			"model.",
		Handler:  (&Server{Server: s}).rewriteAskWithInstructions,
		Resource: "instructed-rewrites", Kind: routing.KindCollection,
		Shape: core.RouteShape{Status: http.StatusAccepted, Response: askroutes.AskRewriteAnswer{}},
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: askroutes.AskRewriteInput{}, Optional: true},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathAsk,
		IDs: &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ActingSessionMismatchRefusal, graphkit.TestModelRefusal, rewriteModelRefusal,
			rewriteNotOpenRefusal, rewriteApprovalRefusal, core.DocumentDeletedRefusal, rewriteInstructionsRefusal,
			instructedRewriteBodyRefusal, rewriteAskIDRefusal,
			{Condition: apicode.AskMissing, Code: apicode.NotFound},
		},
	}
})
