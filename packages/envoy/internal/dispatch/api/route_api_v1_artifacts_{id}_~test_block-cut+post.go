//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/_test/block-cut",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Test hook: {block_id, excerpt, text, text_gone} sets, with no event and no version, the cut a reference read shows for one block of the document to excerpt byte for byte; with text, writes text as the block's latest recorded text and its SHA-256 as the block's; with text_gone, deletes every text recorded of the block. Answers {block_id, text_sha256}." +
		"\n\n" +
		"The block is one of the document's latest indexed version. A block_id that version's index holds no row of is " +
		"404 TARGET_NOT_FOUND (BLOCK_NOT_FOUND at /api/v2). A body with no block_id or no excerpt, with text beside " +
		"text_gone, or with a text where no text of the block is recorded, as after text_gone, is 400 INVALID_BODY. A " +
		"refusal stores nothing. The hook is a fixture writer: a cut that is no prefix of its block's text, and a block " +
		"with no text, are states no writer of the index stores, which the reference graph's read of a task-form comment " +
		"answers all the same.",
	OwnerRules: []store.OwnerRule{store.OwnerMaintainsDocumentWork},
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).seedBlockCut(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      core.RouteShape{Status: http.StatusOK, Response: blockCutAnswer{}, Request: blockCutInput{}},
})
