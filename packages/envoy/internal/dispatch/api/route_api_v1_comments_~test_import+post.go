package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/comments/_test/import",
	Auth:        authAny,
	Description: "Test hook: import one historical issue- or document-owned comment under its preassigned target UUID, with source author and creation time at its initial node and row insertion. Verifies source bytes before deriving references from the whole map. Atomically preserves resolved, resolved_by and resolved_at through the shared resolution mutation; either metadata field may be null on a resolved source comment. An unresolved comment carries neither. Omitted resolution fields retain the open-creation default. The historical comment.created payload records the complete source state without inventing a resolver or a separate resolution event time; the local event log keeps the store clock. Imported replies leave their root's source resolution unchanged. A reply that quotes a block names it with the source's reply_block and source_origins: under the parent's owner lock the reply is written against the one copied block or ask part whose excerpt under both servers' origins is the source's, under the copy's id, or, where several match, against copy_block_id, which must be one of them; reply_block_mapping answers both ids. A removed or deleted block, no match or an unnamed duplicate is 400 ARTIFACT_INPUT naming the stop, with no write. Keeps comment.created as non-dispatchable history and retains mention target/default-mode facts, local feeds and Inbox derivation, without current-role resolution, pending delivery attempts, fallback/recovery obligations or immediate sends. Nested events start published too. handed_back records this reply on its approval ask after the reply exists. Later explicit ordinary resolution and reply operations retain their authorization and routing.",
	Handler:     (*server).importCommentFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusCreated, Response: fixtureCommentReceipt{}, Request: fixtureCommentInput{}},
})
