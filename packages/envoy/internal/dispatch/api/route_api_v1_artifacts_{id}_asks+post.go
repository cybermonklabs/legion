package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var routePostV1ArtifactsIdAsks = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/asks",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "Open an ask on a document. asked_of names a signed-in person's email; otherwise the project default receives the ask. After the write commits, a related-item check searches the document's project for the question and waits at most 5 seconds; the response's advice.suggestions says whether it found related items (outcome, with the reason in missing when not made), how it searched, and the three items most like it with each ask item's answer state. An issue's document, its decisions document included, is 400 ARTIFACT_LINKED whether or not it is retired, naming its issue's routes: ask on it through POST /api/v1/issues/{key}/asks. An ask anchored in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing." +
		" The document must not belong to an issue or to an agent conversation. An asked_of email nobody has signed in with is " +
		"400 ASSIGNEE_NOT_ALLOWED and creates nothing. " + limitedAssigneeDescription + limitedLinkMentionDescription,
	Handler:    (*server).openDocumentAsk,
	Successor:  successorIs(http.MethodPost, "/artifacts/{id}/asks"),
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: displaymodel.AskMentionResponse{}, Request: askroutes.CreateAskInput{}, Advice: displaymodel.WriteAdvice{},
	},
	DecisionBlockExempt: askExemption,
})
