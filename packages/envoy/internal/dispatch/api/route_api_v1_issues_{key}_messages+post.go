package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1IssuesKeyMessages = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerWritesTextReferences, store.OwnerStatesDerivedGraph, store.OwnerReadsThreadDelivery},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/issues/{key}/messages",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Post an issue message; target and delivery address a session or role. A reply names the message it answers in in_reply_to, and one block of it in in_reply_to_block. " + core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE") + " A reply to a deleted message is 409 POST_DELETED: a withdrawn post takes no new text." +
		" " + core.ProjectNamesDescription + core.LimitedLinkMentionDescription +
		" POST /api/v1/agents/{session_id}/messages also accepts in_reply_to_block. For the delivery callback " +
		"POST /api/v1/messages/{id}/reply, it names a block of that message and is not allowed on a " +
		"follow-up. If in_reply_to_block is set, a missing in_reply_to or a block no longer on the parent " +
		"message returns 400 INVALID_MESSAGE. The message response carries the named block’s excerpt in " +
		"reply_block. The reply event uses a shorter preview of that excerpt as reply_body. quote and " +
		"occurrence select text from the named block on all three message routes, using the same matching " +
		"rules as a comment quote. A block quote ambiguity does not include candidate ranges. A reply written " +
		"before deletion keeps its body and place in the thread.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).createMessage(arg0, arg1)
	},
	Replay: func(apiMoveServer *core.Server) core.KeyedReplay {
		return issueMessageReplay(&server{Server: apiMoveServer})
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/messages"),
	WriteClass: core.ScopeProjectForAPI,
	Delegation: core.DelegationIssueMessageForAPI,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: issueMessageResponse{}, Request: core.CreateMessageInput{}, Advice: displaymodel.WriteAdvice{},
	},
})
