package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// rewriteInstructionsMax is the most characters a Rewrite's instructions hold, counted as code
// points once the white space at both ends is trimmed: about 400 words, room for a long
// instruction that stays small beside the record the model call sends.
const rewriteInstructionsMax = 2_000

// askRewriteInput is the optional body of POST /asks/{id}/rewrites: the person's own instructions,
// which the rewrite follows within the rules of what a rewrite keeps.
type askRewriteInput struct {
	Instructions string `json:"instructions,omitempty"`
}

var rewriteInstructionsRefusal = apicode.Refusal{Condition: apicode.RewriteInstructionsOverBound, Code: apicode.RewriteInstructionsTooLong}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/rewrites", Auth: authAny,
		Description: "Rewrite an open question for its reader: answers 202 at once with {ask_id, started, " +
			"rewrite} and rewrites in the background. rewrite is {state, by, at, original, reason?, instructions?} as every " +
			"ask read carries it: rewriting while the rewrite runs. The optional body {instructions} holds the person's own " +
			"instructions, which the rewrite follows within the rules of what a rewrite keeps; no body, or instructions of " +
			"white space alone, rewrites with none, and more than " +
			routeDescriptionNumbers.Sprintf("%d", rewriteInstructionsMax) + " characters, counted as code points once the " +
			"white space at both ends is trimmed, is 400 REWRITE_INSTRUCTIONS_TOO_LONG before any run starts. A run's " +
			"instructions are its rewrite's instructions in every ask read, and the reason of its applied rewrite's " +
			"ask.edited; a run with instructions that a rule of what a rewrite keeps stopped has a reason that starts " +
			"with that rule. One rewrite of an ask runs at a time: a request while one runs starts none " +
			"(started false) and gets that run's result. The rewrite reads Dispatch's record and is applied as soon as the " +
			"model answers. Where the session that asked it is live and its host advertises btw, Dispatch also sends it one " +
			"side question, as a message on its own conversation, unless a run before still waits for the answer to one, " +
			"which this run then waits for; an answer within 60 s refines the applied rewrite, while nothing has edited " +
			"the question since, and a later answer or a refused refine changes nothing. A rewrite that " +
			"changes an option's label, their number or order, the choice, a short first line, a `Ref: ` line, a picture " +
			"line, a link or a decision block's option line is not applied, nor one written over a wording the asking agent " +
			"changed meanwhile; the ask then stays as it was, and ask.rewrite_failed carries why. An applied rewrite keeps " +
			"each option's id, and is a quiet ask.edited from Dispatch holding the old wording, who asked, and whether the " +
			"agent's answer was read; a refine's ask.edited also holds the agent's own wording as rewrite.original. A " +
			"refine is an edit: an answer to the wording before it is 409 ASK_EDITED. ask.rewriting, " +
			"ask.edited and ask.rewrite_failed reach no session as a card. Each request is recorded rewrite_requested. A " +
			"question that is not open is 409 ASK_NOT_OPEN, an approval request 409 ASK_KIND_FIXED, and an id no ask has " +
			"404 NOT_FOUND. An ask held in, anchored to or owned by a deleted document is 410 ARTIFACT_DELETED, naming " +
			"who deleted it and when, before any model call. It needs the person scope, and with no model group for Rewrite and Define " +
			"(DISPATCH_REWRITE_DEFINE_MODEL_*) it is 503 REWRITE_NO_MODEL. A Dispatch-Test-Model header is 400 " +
			"TEST_MODEL_REFUSED but on a server with its test hooks that lists the model it names (DISPATCH_TEST_MODELS).",
		Handler:  s.rewriteAsk,
		Resource: "rewrites", Kind: kindCollection,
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
