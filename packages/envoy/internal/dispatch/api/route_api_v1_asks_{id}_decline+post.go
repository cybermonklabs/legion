package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/asks/{id}/decline",
	Caller:     core.CallerRule{Kind: core.CallerThePersonForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Decline to answer an ask: the person closes it with no answer, and Dispatch writes beside their note the words that tell the asking agent to decide without one. The note is optional, and at most the event body limit (400 CAP_EXCEEDED); the ask resolves with the kind declined, a block ask's block records it as every other resolution does, and an approval request is 409 ASK_NOT_DECLINABLE, being answered with Approve or Request changes." +
		" The body can contain note and actor. Both are optional. A personal token can use actor to identify " +
		"an acting session that the credential does not prove. Dispatch trims note and measures it in UTF-16 " +
		core.RouteDescriptionNumbers.Sprintf("units. A note longer than the %d-unit ask.resolved event body limit returns 400 CAP_EXCEEDED and ",
			contracts.DispatchEventBodyMax) +
		"writes nothing. See GET /api/v1/limits. reason contains only the person’s note. dispatch_words " +
		"contains Dispatch’s instructions to the asking agent: decide without an answer, ask again only if " +
		"the facts change and record any assumptions. A decline note can start with the phrase reserved for " +
		"settlement retractions on the resolve route. A decline is not a retraction. A block ask records its " +
		"resolved state on the block without checking document growth, as the resolve route does. The handler " +
		"checks the ask kind under its owner lock. A request to decline an approval returns 409 " +
		"ASK_NOT_DECLINABLE. An ask on a closed issue returns 409 ISSUE_CLOSED. The full resolution reaches " +
		"ask followers in ask.resolved. A later question opened on the issue can return declined_asks in its " +
		"advice. GET /api/v1/agents/{session_id}/answers shows declined_your_ask to the asking session and " +
		"followers. Other sessions that received the decline see declined_an_ask without dispatch_words. " +
		"A token the secrets broker minted for a person's pod acts for its person but does not decline for " +
		"them: it is 403 PERSON_POD_TOKEN and writes nothing.",
	Handler:     askRoute((*askroutes.Routes).Decline),
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPut, "/asks/{id}/state"),
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	HidesRow:    core.MissingRowV1,
	Shape:       core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedAsk{}, Request: askroutes.DeclineAskInput{}},
})
