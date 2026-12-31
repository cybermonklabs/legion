package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/asks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Open a question ask on an issue, a bearer " +
			"naming its session in actor: kind question (the default) and no other, at most 8 options with unique " +
			"labels, urgency low, med (the default), high or blocking. asked_of names a signed-in person's " +
			"email; otherwise the issue assignee or project default receives the ask. " +
			"under names the node of the issue's conversation tree the ask is written under: the issue itself, dispatch://KEY, or the dispatch:// address of an ask, a comment, a message, a requirement or a check of the issue, a rejected requirement or check included; the ask then stands under it by one part_of, and the answer and the ask.opened event repeat its canonical address in under. A person's ask written under a node and asked of nobody waits on agents: its waiting_on is agent until a reply decides the turn, so no person's Inbox count or waiting count holds it, and its ask.opened reaches the issue's claimant, or the sessions its spec credits where no session claims the issue. An agent answers it with a comment under it and closes it with POST /api/v1/asks/{id}/resolve. after, sent with under, names the node right above the ask's place among the nodes that stand right under under, or under itself for the first place; the ask keeps that place whatever is written later, and without after it stands after every node under under made before it. An after that names no such node the caller can read is 400 UNDER_INPUT. responds_to names an earlier ask or comment of the issue that stands right under the same node as this ask: the ask then holds a responds_to to it, the conversation read sends that address, and without under the ask is written under the node that row stands under, and without after it stands after that row and the rows that respond to it. A responds_to that names no such row the caller can read is 400 UNDER_INPUT, and one on an ask of a document or beside anchor is 400 INVALID_ASK. " +
			core.LimitedAssigneeDescription + core.LimitedLinkMentionDescription +
			"comparison names the comparison that the session started for this question " +
			"(POST /api/v2/issues/{key}/ask-comparisons), or with force the refusal that the ask goes past, and unread says that its result " +
			"could not be read; none of the three refuses the ask, and the answer's comparison {id, outcome, reason?, refusal_unknown?} is " +
			"how the ask left the record of it. " +
			"Answers 201 the ask as GET /api/v2/asks/{id} reads it, with advice beside it. After the write commits, a " +
			"related-item check searches the project for the question and waits at most 5 seconds; the advice's " +
			"suggestions say whether it found related items (outcome, with the reason in missing when not made), how it " +
			"searched, and the three items most like it with each ask item's answer state, and, where the meaning " +
			"search answered, other_projects: at most 2 answered question asks of other projects. 400 INVALID_ASK for " +
			"a question it refuses or an under beside an anchor, 400 UNDER_INPUT for an under that names no node of the issue the caller can read, " +
			"in the same words whatever the cause, 400 ASK_KIND_INPUT for any other kind, 400 CAP_EXCEEDED past a bound, 409 ISSUE_CLOSED on a closed issue, 404 " +
			"ISSUE_NOT_FOUND.",
		Handler:  (&server{Server: s}).openIssueAskV2,
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.CreateAskInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: askroutes.CreatedAskV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{displaymodel.SuggestionsOnlyAdvice{}}, Refusals: core.AnchorRefusalAnswers(),
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Replay: core.ReplayKeptOrRecovered(s, (&server{Server: s}).replayIssueAskV2),
		Refusals: core.AskOpenRefusals(
			core.IssueMissingRefusal, core.IssueClosedRefusal, core.AnchorDocumentMissingRefusal, core.RetiredDecisionsWrittenRefusal,
			core.UnderRefusal, core.AfterRefusal, core.RespondsToRefusal,
		),
	}
})
