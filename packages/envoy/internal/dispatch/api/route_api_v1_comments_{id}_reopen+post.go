package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/comments/{id}/reopen",
	Caller:     callerRule{Kind: callerSignedIn},
	Sight:      sightPath,
	Description: "Reopen a resolved comment thread. The reopen records the writer: a session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing." +
		" To reopen a thread, name its root comment, not a reply or a comment in an ask thread.",
	Handler:     (*server).reopenComment,
	GoingExempt: goingWriteLeftOutToolCall,
	Reread:      (*server).rereadComment,
	Successor:   successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusOK, Response: shapedComment{}, Request: actorInput{}, OptionalRequest: true},
})
