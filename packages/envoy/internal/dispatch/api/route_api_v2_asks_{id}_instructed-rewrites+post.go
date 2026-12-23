package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// rewriteInstructionsMax is the most characters a Rewrite's instructions hold, counted as code
// points once the white space at both ends is trimmed: about 400 words, room for a long
// instruction that stays small beside the record the model call sends.
const rewriteInstructionsMax = 2_000

// askRewriteInput is the body of POST /asks/{id}/instructed-rewrites: the person's own
// instructions, which the rewrite follows within the rules of what a rewrite keeps. It is a route
// of its own, not a member of POST /asks/{id}/rewrites, because a build that does not know the
// member would rewrite without the instructions and answer 202
// (docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once"); a build that
// does not know this route answers 404, which the page sends again. For the same reason the route
// refuses a member this type does not declare, rather than ignore it (instructedRewriteBody): a
// member it takes later ships as a route of its own too.
type askRewriteInput struct {
	Instructions string `json:"instructions"`
}

var rewriteInstructionsRefusal = apicode.Refusal{Condition: apicode.RewriteInstructionsOverBound, Code: apicode.RewriteInstructionsTooLong}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/instructed-rewrites", Auth: authAny,
		Sight: sightPath,
		Description: "Rewrite an open question for its reader with the person's own instructions, {instructions}, which " +
			"the rewrite follows within the rules of what a rewrite keeps; it is POST /asks/{id}/rewrites in every other way, " +
			"and answers as it does: 202 at once with {ask_id, started, rewrite}. The body is optional: no body, {} and " +
			"instructions of white space alone rewrite with none. A member the body does not declare is 400 INVALID_JSON " +
			"naming it, and instructions of null 400 INVALID_JSON, before the ask is read. More than " +
			routeDescriptionNumbers.Sprintf("%d", rewriteInstructionsMax) + " characters, counted as code points once the " +
			"white space at both ends is trimmed, is 400 REWRITE_INSTRUCTIONS_TOO_LONG before any run starts. A run's " +
			"instructions are its rewrite's instructions in every ask read, and the reason of its applied rewrite's " +
			"ask.edited; a run with instructions that a rule of what a rewrite keeps stopped has a reason that starts " +
			"with that rule, and the applied rewrite of a run whose model kept such a rule against the instructions has " +
			"that rule's sentence as its reason in every ask read. A request while a run of the ask runs starts none " +
			"(started false) and gets that run's result, whose instructions may be another request's or none. Each " +
			"request is recorded rewrite_requested. A question that is not open is 409 ASK_NOT_OPEN, an approval request " +
			"409 ASK_KIND_FIXED, and an id no ask has 404 NOT_FOUND, as is an ask of a project the caller does not " +
			"read. An ask held in, anchored to or owned by a deleted " +
			"document is 410 ARTIFACT_DELETED, naming who deleted it and when, before any model call. It needs the person " +
			"scope, and with no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*) it is 503 " +
			"REWRITE_NO_MODEL. A Dispatch-Test-Model header is 400 TEST_MODEL_REFUSED but on a server with its test " +
			"hooks that lists the model it names (DISPATCH_TEST_MODELS).",
		Handler:  s.rewriteAskWithInstructions,
		Resource: "instructed-rewrites", Kind: kindCollection,
		Shape:       routeShape{Status: http.StatusAccepted, Response: askRewriteAnswer{}},
		Body:        requestBody{Kind: bodyJSON, Type: askRewriteInput{}, Optional: true},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathAsk,
		IDs: &idRoute{Kind: "ask", NotFound: apicode.NotFound},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, actingSessionMismatchRefusal, testModelRefusal, rewriteModelRefusal,
			rewriteNotOpenRefusal, rewriteApprovalRefusal, documentDeletedRefusal, rewriteInstructionsRefusal,
		},
	}
})
