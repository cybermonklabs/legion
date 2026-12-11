package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/comments/{id}/followers", Auth: authAny,
		Read: readNoHistory,
		Description: "List the sessions a person's later reply in a comment's thread reaches by the thread itself: " +
			"each session that follows it (how explicit), wrote a comment in it (how writer), or wrote its document " +
			"(how document), less each session whose leave of it stands (DELETE " +
			"/api/v1/comments/{id}/followers/{session_id}). {id} is any comment of the thread, its first or a reply. " +
			"The thread's writers come first, its first comment's then each reply's in the order they were written, " +
			"then the document's credits, then the sessions that follow it and are neither. Each carries the newest " +
			"title the session stamped, empty where it stamped none; [] when nobody follows. Delivery applies one more " +
			"rule the list does not model: a person's comment on an issue a session claims does not reach a session " +
			"only the document credits. The holder of the issue's claim and of its route, and a session a reply " +
			"mentions, are reached by their own rules and are not listed. Any credential that can read the comment's " +
			"project may call it. 404 COMMENT_NOT_FOUND for an id no comment has, or a comment of a project the " +
			"caller cannot read; 409 ASK_THREAD for a comment in an ask's thread, whose followers GET " +
			"/api/v1/asks/{id}/followers lists; 409 THREAD_ROOTLESS (INVALID_COMMENT under /api/v1) for a thread " +
			"that reaches no first comment.",
		Handler:  s.listCommentThreadFollowers,
		Resource: "followers", Kind: kindReport,
		Shape: routeShape{Status: http.StatusOK, Response: commentThreadFollowers{}},
		IDs:   v2CommentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, commentMissingRefusal,
			{Condition: apicode.CommentInAskThread, Code: apicode.AskThread},
			{Condition: apicode.ThreadWithoutRoot, Code: apicode.ThreadRootless},
		},
	}
})
