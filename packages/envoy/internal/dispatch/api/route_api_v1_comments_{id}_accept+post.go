package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/comments/{id}/accept",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Accept a suggestion, applying its replacement. The accept records the writer: a session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing. A suggestion in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
		" A suggestion over part of a link written as its own text - a bare URL, an autolink, a www. link or an email " +
		"address - is 400 INVALID_OP on replace_with, naming the whole link text, and leaves the suggestion open, since the " +
		"accept would leave a link that shows one address and goes to another. A suggestion over the whole text of such a " +
		"link leaves the link to its replacement: an address there is a link to that address, and words that are no " +
		"address are written with no link." +
		" Accept applies the replacement of an anchored suggestion. An accept returns 413 CAP_EXCEEDED if it " +
		core.RouteDescriptionNumbers.Sprintf("makes the stored Markdown larger than before and larger than %d MiB, or heavier than before and "+
			"heavier than %d weighted elements. The suggestion stays open. If a concurrent browser deletion ",
			pmdoc.MaxDocumentBytes>>20, pmdoc.MaxDocumentElements) +
		"removes the change before version rendering, the accept returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE " +
		"and leaves the suggestion open. If it removes the change after rendering but before the version " +
		"reaches the room, the accept stands and returns 200 with lost: true.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).acceptComment(arg0, arg1)
	},
	GoingExempt: core.GoingWriteLeftOutToolCall,
	Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&server{Server: apiMoveServer}).rereadComment(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "comment", NotFound: apicode.NotFound},
	HidesRow:   core.MissingRowV1,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.AcceptedComment{}, Request: core.ActorInput{}, OptionalRequest: true,
		Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.EditLostError{}}},
	},
})
