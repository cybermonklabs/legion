package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var plainRewriteBodyRefusal = apicode.Refusal{Condition: apicode.RewriteBodyGiven, Code: apicode.InvalidJSON}

var rewriteAskIDRefusal = apicode.Refusal{Condition: apicode.RewriteAskIDNotUUID, Code: apicode.AskIDInput}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/rewrites", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "PUT /asks/{id}/rewrite takes the place of this route. Rewrite an open question for its reader: answers 202 at once with {ask_id, started, " +
			"rewrite} and rewrites in the background. rewrite is {state, by, at, original, reason?, instructions?} as every " +
			"ask read carries it: rewriting while the rewrite runs. A Rewrite with the person's own instructions is POST " +
			"/asks/{id}/instructed-rewrites. One rewrite of an ask runs at a time: a request while one runs starts none " +
			"(started false) and gets that run's result. The rewrite reads Dispatch's record and is applied, or fails, once " +
			"its side question, where one goes, is stored or known not to go, or once the run's bound has passed. Where the " +
			"session that asked it is live and its host advertises btw, Dispatch also sends it one " +
			"side question, as a message on its own conversation, unless a run before still waits for the answer to one, " +
			"which this run then waits for; an answer within 60 s refines the applied rewrite, while nothing has edited " +
			"the question since, and a later answer or a refused refine changes nothing. A rewrite that " +
			"changes an option's label, their number or order, the choice, a short first line, a `Ref: ` line, a picture " +
			"line, a link or a decision block's option line is not applied, nor one written over a wording the asking agent " +
			"changed meanwhile, or over a decision block in which anybody changed the question, an option or the choice " +
			"meanwhile, typing that no version holds included; the ask then stays as it was, and ask.rewrite_failed carries " +
			"why. An applied rewrite keeps " +
			"each option's id, and is a quiet ask.edited from Dispatch holding the old wording, who asked, and whether the " +
			"agent's answer was read; a refine's ask.edited also holds the agent's own wording as rewrite.original. A " +
			"refine is an edit: an answer to the wording before it is 409 ASK_EDITED. ask.rewriting, " +
			"ask.edited and ask.rewrite_failed reach no session as a card. It takes no body: an empty one, or one of " +
			"white space alone, is the Rewrite, and one that holds anything else is 400 INVALID_JSON, naming what it " +
			"holds and, where that is instructions, POST /asks/{id}/instructed-rewrites, before the ask is read: it " +
			"starts no run. Each request for an ask is recorded rewrite_requested once, but one answered 503 WRITE_CONFLICT is not. A " +
			"question that is not open is 409 ASK_NOT_OPEN, an approval request 409 ASK_KIND_FIXED, and an id no ask has " +
			"404 NOT_FOUND, as is an ask of a project the caller does not read. An ask held in, anchored to or " +
			"owned by a deleted document is 410 ARTIFACT_DELETED, naming " +
			"who deleted it and when, before any model call. It needs the person scope, and with no model group for Rewrite and Define " +
			"(DISPATCH_REWRITE_DEFINE_MODEL_*) it is 503 REWRITE_NO_MODEL. A Dispatch-Test-Model header is 400 " +
			"TEST_MODEL_REFUSED: a deployment serves no test model.",
		Handler:     func(w http.ResponseWriter, r *http.Request) { (&Server{Server: s}).AskRoutes().Rewrite(w, r) },
		GoingExempt: core.GoingWriteNoToolYet,
		Resource:    "rewrites", Kind: routing.KindCollection,
		Shape: core.RouteShape{Status: http.StatusAccepted, Response: askroutes.AskRewriteAnswer{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathAsk,
		IDs: &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ActingSessionMismatchRefusal, graphkit.TestModelRefusal, rewriteModelRefusal,
			rewriteNotOpenRefusal, rewriteApprovalRefusal, core.DocumentDeletedRefusal, plainRewriteBodyRefusal,
			{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
			{Condition: apicode.JSONBodyUnreadable, Code: apicode.RequestBodyUnreadable},
			rewriteAskIDRefusal, {Condition: apicode.AskMissing, Code: apicode.NotFound},
		},
	}
})
