package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/comments/{id}/accept",
	Caller:     callerRule{Kind: callerSignedIn},
	Sight:      sightPath,
	Description: "Accept a suggestion, applying its replacement. The accept records the writer: a session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing. A suggestion in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
		" A suggestion over part of a link written as its own text - a bare URL, an autolink, a www. link or an email " +
		"address - is 400 INVALID_OP on replace_with, naming the whole link text, and leaves the suggestion open, since the " +
		"accept would leave a link that shows one address and goes to another. A suggestion over the whole text of such a " +
		"link leaves the link to its replacement: an address there is a link to that address, and words that are no " +
		"address are written with no link." +
		" Accept applies the replacement of an anchored suggestion. An accept returns 413 CAP_EXCEEDED if it " +
		routeDescriptionNumbers.Sprintf("makes the stored Markdown larger than before and larger than %d MiB, or heavier than before and "+
			"heavier than %d weighted elements. The suggestion stays open. If a concurrent browser deletion ",
			pmdoc.MaxDocumentBytes>>20, pmdoc.MaxDocumentElements) +
		"removes the change before version rendering, the accept returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE " +
		"and leaves the suggestion open. If it removes the change after rendering but before the version " +
		"reaches the room, the accept stands and returns 200 with lost: true.",
	Handler:     (*server).acceptComment,
	GoingExempt: goingWriteLeftOutToolCall,
	Reread:      (*server).rereadComment,
	Successor:   successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: acceptedComment{}, Request: actorInput{}, OptionalRequest: true,
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: editLostError{}}},
	},
})
