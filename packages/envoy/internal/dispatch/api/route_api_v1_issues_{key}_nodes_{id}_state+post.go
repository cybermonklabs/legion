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
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/state",
	Auth:        authAny,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/state",
	Auth:        authAny,
=======
	OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/state", Auth: authAny,
>>>>>>> origin/legion/i19-e812
	Sight:       sightPath,
	Description: "Write the node state of the node {id} names {state, actor?}: proposed, overtaken or live on any node the store holds that is not gone but the block of an :::ask block of a document, and gone only on a node that belongs to no document - a lens, a finding, a risk or a constraint - since a document's own write removes its block. gone is final: any write on a gone node is 409 NODE_GONE, naming the node, since proposed, overtaken or live would bring it back, and a block of a document a version dropped would then read as a present block no version holds. The write that takes a lens, a finding, a risk or a constraint to gone takes its whole current part_of subtree to gone in the same write, at every depth and whatever each node's kind - a finding or a risk under a lens, a lens invoked on a lens, a finding, a risk or a constraint, and all that stands under each - those the caller may not see included, each with one state tuple written by the caller, so no read by its own address answers one of them once the node above it is gone. That write holds the issue's owner lock, and a write that found the node it is written on or under before that write committed reads it again under the same lock and is refused 409 NODE_GONE, so nothing is written under a gone node; a write that found the far end of its tuple - the lens a lens is triggered by, a triggered_by's lens or a constrained_by's constraint - and that such a write took gone answers the 404 NOT_FOUND an address nobody holds answers, so no tuple points at a gone node. A stale node - a lens whose recorded document row no longer stands at its document's address, and every node under one - is a gone node to each of these writes: 409 NODE_GONE on it or under it, and that 404 NOT_FOUND as a far end. A block of an ask, a comment or a message is no node the store holds: every read answers it live, and every value on it is 409 NODE_STATE_NOT_WRITABLE, saying so. A write on the block of an :::ask block of a document is 409 ASK_HOLDS_STATE and writes nothing, naming the ask whose node holds the question's state (the block's own ask or the source ask for a copy) by its dispatch://<KEY>/ask/<uuid> address, or saying no ask holds the question yet; a write by the ask's own address, ask/<uuid> or dispatch://<KEY>/ask/<uuid>, writes the ask's node as it writes any other, so one question holds one state. {id} is the node's store address under the issue (`<ref_key>#<block id>` for a block of a document, `lens/<uuid>`, or its whole dispatch:// address), percent-encoded as one path segment; a node the caller may not see under the issue is 404 NOT_FOUND, gone or not, in the words a node nobody wrote answers but for the id. " + blockIndexOwedDescription("A block", blockIndexOwedResolved) + ". A write on a node that stands on a document an earlier build marked deleted - the document's own node, or a lens, a finding or a risk that stands on it - is 410 ARTIFACT_DELETED, naming who deleted the document and when, whichever of the five values it asks, and writes nothing. The value is checked first: a word that is none of live, gone, proposed, settled and overtaken is 400 INVALID_ATTRIBUTE_VALUE, naming the attribute state and the word, and nothing is read or stored. settled is 409 NODE_STATE_NOT_WRITABLE, since POST /api/v1/issues/{key}/nodes/{id}/settle alone settles a proposed node, and so is gone on a block of a document or an issue, a document, an ask, a comment or a message, each naming the node's kind, its state and the value asked for. A move of a lens, a finding, a risk or a constraint into gone is a person's alone - a browser's cookie, or a token holding the person scope - since it takes what the caller may not see: any other caller, the node's own author included, is 403 STATE_NOT_PERMITTED naming the node, in the same words whatever stands under it, since the refusal reads nothing under the node, and an agent marks a node it wrote overtaken instead. Any other move of a node into or out of proposed or settled, other than the settle itself, takes the settle's caller rule: a person makes it on any node, and any other caller only on a node whose recorded author, its made_by, is the author its credential proves, by the one author rule the settle reads; any other is 403 STATE_NOT_PERMITTED, naming the node, and nothing is stored, so the deployment's shared agent token makes no such move. A move out of settled undoes a decision, a move out of proposed ends a proposal and counts a proposed check or plan task as serving its requirement as a settle would, and a move into proposed takes a requirement's gaps out of the coverage read and the approval request. The write appends one state tuple on each node it moves, written by the caller - a person's as the person it acts for, whichever of that person's credentials made it, as the settle's is - and no event, and every read of the node answers the new state at once; a write of the state the node holds appends nothing and takes no caller rule, since it moves nothing. The node's row keeps the cause it held, its source_event: a write of its state is no cause of the node's other facts, so the next index pass of a block's document does not stamp that version's event on a block the version did not change. Answers 200 {node: {address, kind, state, visibility}, previous}, previous the state it held before.",
	Handler:     (*server).writeNodeStateRoute,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a node's store address under the issue, which FindNodeUnderIssue decodes and no prefix shortens"},
	Shape: routeShape{
		Status: http.StatusOK, Response: nodeStateWritten{}, Request: nodeStateInput{},
		Refusals: []routeAnswer{{Status: http.StatusGone, Body: artifactDeletedBody{}}},
	},
})
