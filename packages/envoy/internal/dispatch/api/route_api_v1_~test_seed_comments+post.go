//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/seed/comments",
	Auth:        authAny,
	Description: "Test hook: writes comment rows straight into the database, which the comment route cannot: one comment whose body holds a decision block (the route refuses it, 400 DECISION_BLOCK_IN_BODY) or that carries an id of its own so two ids share a prefix; bulk_reply_threads, `count` unread reply threads of a reader and a session on one issue, whose rows fire the user_threads triggers as any comment does; or scale_comments, the comments of a very large issue with the comment.created event of each, appended through the event log's own append and written as published. Exactly one member of {comment, bulk_reply_threads, scale_comments} must be set. Answers {ok, id} for a comment and {ok, comments: [{id, seq}]} for scale_comments, the oldest event first.",
	Handler:     (*server).seedComments,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testSeedCommentsAnswer{}, Request: testSeedCommentsInput{}},
})
