package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
<<<<<<< 05a4f6ee
	OwnerRules:  []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/findings",
	Auth:        authAny,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/findings",
	Auth:        authAny,
=======
	OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/findings", Auth: authAny,
>>>>>>> origin/legion/i19-e812
	Sight:       sightPath,
	Description: "Add one finding to a lens {text, visibility?}: a block node under the lens {id} names, at a random block id, addressed dispatch://lens/<uuid>#b-<id>, after every finding the lens holds. {id} is the lens's store address under the issue (lens/<uuid>, or its dispatch:// address), percent-encoded as one path segment; a node the caller may not see under the issue is 404 NOT_FOUND, a gone one 409 NODE_GONE, naming it, and a node that is no lens 400 INVALID_POINTER; visibility author is 403 AUTHOR_NAMES_NOBODY on a credential that proves no author. " + blockIndexOwedDescription("A block", blockIndexOwedResolved) + ". A lens that stands on a deleted document is 410 ARTIFACT_DELETED, naming who deleted the document and when. With no visibility the finding takes its lens's; visibility project under a lens reserved for its author is 400 VISIBILITY_WIDER_THAN_PARENT, naming the finding and the lens, and stores nothing. An empty text is 400 FINDING_INPUT. A refused write stores nothing, and the write appends no event. Answers 201 with the finding: its address, id, block_id, its lens's address, text, author, created_at, state and visibility. A caller that sent Dispatch-Trees: 1 is also given text_tree, the text as the tree a reader is shown.",
	Handler:     (*server).addLensFinding,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a node's store address under the issue, which FindNodeUnderIssue decodes and no prefix shortens"},
	Shape: routeShape{
		Status: http.StatusCreated, Response: lensFinding{}, Request: lensFindingInput{},
		Refusals: []routeAnswer{{Status: http.StatusGone, Body: artifactDeletedBody{}}},
	},
})
