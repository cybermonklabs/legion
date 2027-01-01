package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/asks/{id}/rewrite", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Rewrite an open question for its reader: answers 202 at once with {ask_id, started, rewrite} and rewrites " +
			"in the background. rewrite is {state, by, at, original, reason?, instructions?} as every ask read carries it: " +
			"rewriting while the rewrite runs. GET /asks/{id}/rewrite reads it, and streams its draft.\n\n" +
			"The body is optional. Its instructions are the person's own, which the rewrite follows within the rules of what a " +
			"rewrite keeps; no body, {} and instructions of white space alone rewrite with none. More than " +
			core.RouteDescriptionNumbers.Sprintf("%d", askroutes.MaxInstructions) + " characters, counted as code points once the " +
			"white space at both ends is trimmed, is 400 REWRITE_INSTRUCTIONS_TOO_LONG, and a member the body does not declare " +
			"and instructions of null are 400 INVALID_JSON, before the ask is read.\n\n" +
			"An ask has one rewrite. A PUT while a run of the ask runs joins it: it starts none (started false) and answers that " +
			"run's rewrite, whose instructions may be another request's or none. A PUT after the run ended starts a new run, whose " +
			"rewrite takes the place of the one before. A repeat with the Idempotency-Key of an earlier PUT answers as that PUT " +
			"did and starts no run. Each request is recorded rewrite_requested.\n\n" +
			"The rewrite reads Dispatch's record and is applied as soon as the model answers. Where the session that asked the " +
			"question is live and its host advertises btw, Dispatch also sends it one side question, as a message on its own " +
			"conversation, unless a run before still waits for the answer to one, which this run then waits for; an answer within " +
			"60 s refines the applied rewrite, while nothing has edited the question since, and a later answer or a refused refine " +
			"changes nothing. A rewrite that changes an option's label, their number or order, the choice, a short first line, a " +
			"`Ref: ` line, a picture line, a link or a decision block's option line is not applied, nor one written over a wording " +
			"the asking agent changed meanwhile; the ask then stays as it was, and ask.rewrite_failed carries why. With " +
			"instructions, that reason starts with the rule, and a rewrite that kept a rule against the instructions has the " +
			"rule's sentence as its reason. An applied rewrite keeps each option's id, and is a quiet ask.edited from Dispatch " +
			"holding the old wording, who asked, the instructions as its reason, and whether the agent's answer was read; a " +
			"refine's ask.edited also holds the agent's own wording as rewrite.original. A refine is an edit: an answer to the " +
			"wording before it is 409 ASK_EDITED. ask.rewriting, ask.edited and ask.rewrite_failed reach no session as a card.\n\n" +
			"A question that is not open is 409 ASK_NOT_OPEN, an approval request 409 ASK_KIND_FIXED, and an id no ask has 404 " +
			"NOT_FOUND, as is an ask of a project the caller does not read. An ask held in, anchored to or owned by a deleted " +
			"document is 410 ARTIFACT_DELETED, naming who deleted it and when, before any model call. It needs the person scope, " +
			"and with no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*) it is 503 REWRITE_NO_MODEL. A " +
			"Dispatch-Test-Model header is 400 TEST_MODEL_REFUSED: a deployment serves no test model.",
		Handler:  (&Server{Server: s}).putAskRewrite,
		Resource: "rewrite", Kind: core.KindSingletonForAPI,
		Shape: core.RouteShape{Status: http.StatusAccepted, Response: askroutes.AskRewriteAnswer{}},
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.AskRewriteInput{}, Optional: true},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathAskForAPI,
		GoingExempt: core.GoingWriteNoToolYet,
		IDs:         &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ActingSessionMismatchRefusal, graphkit.TestModelRefusal, rewriteModelRefusal,
			rewriteNotOpenRefusal, rewriteApprovalRefusal, core.DocumentDeletedRefusal, rewriteInstructionsRefusal,
			instructedRewriteBodyRefusal, rewriteAskIDRefusal,
			{Condition: apicode.RewrittenAskMissing, Code: apicode.NotFound},
		},
	}
})
