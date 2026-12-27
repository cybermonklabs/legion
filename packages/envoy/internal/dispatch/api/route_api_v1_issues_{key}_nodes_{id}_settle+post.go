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
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/settle",
	Auth:        authAny,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/settle",
	Auth:        authAny,
=======
	OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/settle", Auth: authAny,
>>>>>>> origin/legion/i19-e812
	Sight:       sightPath,
	Description: "Settle the proposed node {id} names {actor?}, or an empty body: one state tuple at settled, written by the caller, and no event. {id} is the node's store address under the issue, percent-encoded as one path segment; a node the caller may not see under the issue is 404 NOT_FOUND, in the words a node nobody wrote answers but for the id. A gone node is 409 NODE_GONE, naming it, and so is a stale one - a lens whose recorded document row no longer stands at its document's address, or a node under one; a settle that found the node before a write took it to gone reads it again under the issue's owner lock, which that write holds too, and is refused the same. " + blockIndexOwedDescription("A block", blockIndexOwedResolved) + ". A node that stands on a deleted document - the document's own node, or a lens, a finding or a risk that stands on it - is 410 ARTIFACT_DELETED, naming who deleted the document and when, proposed or not, and writes nothing. A settle on the block of an :::ask block of a document is 409 ASK_HOLDS_STATE and writes nothing, naming the ask whose node holds the question's state (the block's own ask or the source ask for a copy) by its dispatch://<KEY>/ask/<uuid> address, or saying no ask holds the question yet. Any other node that is not at proposed is 409 NODE_NOT_PROPOSED. A person settles any proposal - a browser's cookie, or a token holding the person scope, whose settle is written as the person it acts for - and any other caller only a proposal whose recorded author (its made_by; for a block of a document, the writer of the version that first held the block, never whoever marked it proposed) is the author its credential proves, by the one author rule that decides who reads a node reserved for its author: the same person for a personal token or a broker session that names a person, the same session for a broker session that names none, and the same workload for a pod's service-account token; any other is 403 SETTLE_NOT_PERMITTED, naming the node. The deployment's shared agent token proves no author, so it settles nothing. Answers 200 {node: {address, kind, state, visibility}, previous}.",
	Handler:     (*server).settleNode,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a node's store address under the issue, which FindNodeUnderIssue decodes and no prefix shortens"},
	Shape: routeShape{
		Status: http.StatusOK, Response: nodeStateWritten{}, Request: actorInput{}, OptionalRequest: true,
		Refusals: []routeAnswer{{Status: http.StatusGone, Body: artifactDeletedBody{}}},
	},
})
