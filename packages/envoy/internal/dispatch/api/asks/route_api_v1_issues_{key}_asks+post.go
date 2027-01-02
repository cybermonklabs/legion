package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/asks",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Open a question ask on an issue (options optional). asked_of names a signed-in person's email; otherwise the issue assignee or project default receives the ask. After the write commits, a related-item check searches the project for the question and waits at most 5 seconds; the response's advice.suggestions says whether it found related items (outcome, with the reason in missing when not made), how it searched, and the three items most like it with each ask item's answer state. An ask anchored in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
		" " + issuekit.AskedOfDescription + issuekit.LimitedLinkMentionDescription +
		" A new ask can carry an anchor. Use {artifact, quote, occurrence?} for a new quote mark or " +
		"{artifact, mark_id} for an existing browser mark. The server writes the ask ID and author on a quote " +
		"mark, with `unknown` as the author of an agent's ask. The marks are part of the live document, not its rendered Markdown. A quote mark that " +
		"increases the total size of comment, suggestion and ask mark IDs and authors past " + docs.MaxAnchorSizeText() + " returns 413 " +
		"CAP_EXCEEDED with the limit and both sizes. A caller without the person scope may also name asked_of. " +
		"An unknown asked_of email is 400 ASSIGNEE_NOT_ALLOWED and creates nothing. An explicitly named " +
		"recipient remains selected even if they were the issue's assignee at creation and the issue is " +
		"later reassigned. The create response names the recipient in waiting_on_person, and the " +
		"ask.opened event records asked_of. under names the node of the issue's conversation tree the ask is written under: the issue itself, dispatch://KEY, or the dispatch:// address of an ask, a comment, a message, a requirement or a check of the issue, a rejected requirement or check included; the ask then stands under it by one part_of, and the answer and the ask.opened event repeat its canonical address in under. A person's ask written under a node and asked of nobody waits on agents: its waiting_on is agent until a reply decides the turn, so no person's Inbox count or waiting count holds it, and its ask.opened reaches the issue's claimant, or the sessions its spec credits where no session claims the issue. An agent answers it with a comment under it and closes it with POST /api/v1/asks/{id}/resolve. after, sent with under, names the node right above the ask's place among the nodes that stand right under under, or under itself for the first place; the ask keeps that place whatever is written later, and without after it stands after every node under under made before it. An after that names no such node the caller can read is 400 UNDER_INPUT, but where the node after names stands under a criterion that stands right under under, with only criteria between them, as the read without include=criteria lists that node under under, the ask stands right after that criterion. responds_to names an earlier ask or comment of the issue that stands right under the same node as this ask: the ask then holds a responds_to to it, the conversation read sends that address, and without under the ask is written under the node that row stands under, and without after it stands after that row and the rows that respond to it. A responds_to that names no such row the caller can read is 400 UNDER_INPUT, and one on an ask of a document or beside anchor is 400 INVALID_ASK.",
	OwnerRules: []store.OwnerRule{store.OwnerWeighsRelatedTerms},
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.AskRecovery]{Write: (&Server{Server: s}).openIssueAsk, Replay: (&Server{Server: s}).replayIssueAsk, KeepsAnswer: true}.On(s)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/asks"),
	WriteClass: routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: askroutes.CreatedAsk{}, Request: askroutes.CreateAskInput{}, Advice: displaymodel.WriteAdvice{},
	},
})
