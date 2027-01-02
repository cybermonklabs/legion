package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/comments/{id}/followers", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "List the agents a person's later reply in a comment's thread reaches: " +
			"each agent that follows it (how explicit), wrote a comment in it (how writer), or wrote its document " +
			"(how document), and, while the comment's issue has no route and no agent claimant, each agent " +
			"that wrote the issue's spec (how spec), less each agent whose leave of it stands (DELETE " +
			"/api/v2/comments/{id}/followers/{session_id}), and less each agent the caller may not see, which " +
			"the reply reaches all the same. {id} is any comment of the thread, its first or a reply. " +
			"The thread's writers come first, its first comment's then each reply's in the order they were written, " +
			"then the document's credits, then the agents that follow it and are none of these, then the spec's " +
			"credits. Each agent comes once, at the first place that holds it; its how is explicit where it follows " +
			"the thread, else the first of writer, document and spec that names it. Each carries the newest " +
			"title the agent stamped, empty where it stamped none; [] when there is no agent to list. Delivery applies one more " +
			"rule the list does not model: a person's comment on an issue an agent claims does not reach an agent " +
			"only the document credits. The holder of the issue's claim and of its route, and an agent a reply " +
			"mentions, are reached by their own rules and are not listed. Any credential that can read the comment's " +
			"project may call it. 404 COMMENT_NOT_FOUND for an id no comment has, or a comment of a project the " +
			"caller cannot read; 409 ASK_THREAD for a comment in an ask's thread, whose followers GET " +
			"/api/v2/asks/{id}?include=thread lists; 409 THREAD_ROOTLESS (INVALID_COMMENT under /api/v1) for a thread " +
			"that reaches no first comment.",
		Handler:  (&Server{Server: s}).listCommentThreadFollowers,
		Resource: "followers", Kind: routing.KindReport,
		Shape: core.RouteShape{Status: http.StatusOK, Response: commentThreadFollowers{}},
		IDs:   V2CommentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal, CommentMissingRefusal,
			core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal,
			{Condition: apicode.CommentInAskThread, Code: apicode.AskThread},
			{Condition: apicode.ThreadWithoutRoot, Code: apicode.ThreadRootless},
		},
	}
})
