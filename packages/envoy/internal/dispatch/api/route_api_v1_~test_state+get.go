//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/_test/state",
	Auth:        authAny,
	Description: "Test hook: reads state of the database no product route answers, by ?kind=: inbox_unread (with login) answers how many of the login's thread rows are unread; drain (with artifact_id and issues, each optional) answers what the server still owes the rows it wrote: the documents owed a settlement, the document versions and the comments' blocks the block index owes, the comments that name no node, the reference-forms queue, the block index's event cursors, the check results and pull request heads held, the transactions open on the database, and, for artifact_id, that document's own settlement, latest and indexed version and forms owed. A missing or unknown kind, a parameter the kind does not take or a parameter given twice is 400 INVALID_QUERY.",
	Handler:     (*server).getTestState,
	TestHook:    true,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: testStateAnswer{}, Params: testStateQuery{}},
})
