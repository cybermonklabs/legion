package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/comments/_test/import",
	Auth:        authAny,
	Description: "Test hook: import one historical issue- or document-owned comment under its preassigned target UUID, with source author and creation time at its initial node and row insertion. Verifies source bytes before deriving references from the whole map. Keeps comment.created as non-dispatchable history and retains mention target/default-mode facts, local feeds and Inbox derivation, without current-role resolution, pending delivery attempts, fallback/recovery obligations or immediate sends. Nested events start published too. handed_back records this reply on its approval ask after the reply exists. Resolution remains a separate ordinary operation.",
	Handler:     (*server).importCommentFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusCreated, Response: fixtureCommentReceipt{}, Request: fixtureCommentInput{}},
})
