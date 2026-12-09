package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/block-cut",
	Auth:        authAny,
	Description: "Test hook: {block_id, excerpt, text, text_gone} sets, with no event and no version, the cut a reference read shows for one block of the document to excerpt byte for byte; with text, writes text as the block's latest recorded text and its SHA-256 as the block's; with text_gone, deletes every text recorded of the block. Answers {block_id, text_sha256}.",
	Handler:     (*server).seedBlockCut,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusOK, Response: blockCutAnswer{}, Request: blockCutInput{}},
})
