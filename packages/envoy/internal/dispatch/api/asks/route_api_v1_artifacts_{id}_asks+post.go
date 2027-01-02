package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/asks",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Open an ask on a document. asked_of names a signed-in person's email; otherwise the project default receives the ask. After the write commits, a related-item check searches the document's project for the question and waits at most 5 seconds; the response's advice.suggestions says whether it found related items (outcome, with the reason in missing when not made), how it searched, and the three items most like it with each ask item's answer state. An issue's document, its decisions document included, is 400 ARTIFACT_LINKED whether or not it is retired, naming its issue's routes: ask on it through POST /api/v1/issues/{key}/asks. An ask anchored in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing." +
		" The document must not belong to an issue or to an agent conversation. An asked_of email nobody has signed in with is " +
		"400 ASSIGNEE_NOT_ALLOWED and creates nothing. " + issuekit.AskedOfDescription + issuekit.LimitedLinkMentionDescription,
	OwnerRules: []store.OwnerRule{store.OwnerWeighsRelatedTerms, store.OwnerPicksSearchCandidates, store.OwnerWalksMeaningVectors},
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.AskRecovery]{Write: (&Server{Server: s}).openDocumentAsk, Replay: (&Server{Server: s}).replayDocumentAsk, KeepsAnswer: true}.On(s)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/artifacts/{id}/asks"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: askroutes.CreatedAsk{}, Request: askroutes.CreateAskInput{}, Advice: displaymodel.WriteAdvice{},
	},
})
