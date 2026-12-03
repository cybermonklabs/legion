package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/asks",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerIssueAncestors, store.OwnerLookupAskAnsweredEvents, store.OwnerLookupAskMatches, store.OwnerLookupCommentMatches, store.OwnerLookupDocumentAnchoredAsks, store.OwnerLookupDocumentAnchoredComments, store.OwnerLookupDocumentMatches, store.OwnerLookupIssueMatches, store.OwnerLookupIssueMessageMatches, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "Open a question ask on an issue (options optional). After the write commits, a related-item check searches the project for the question and waits at most 5 seconds; the response's advice.suggestions says whether it found related items (outcome, with the reason in missing when not made), how it searched, and the three items most like it with each ask item's answer state.",
	Handler:     (*server).createAsk,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/asks"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: shapedAsk{}, Request: createAskInput{}, Advice: writeAdvice{},
	},
})
