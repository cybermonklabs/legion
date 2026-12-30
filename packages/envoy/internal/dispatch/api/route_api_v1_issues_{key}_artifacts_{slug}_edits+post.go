package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1IssuesKeyArtifactsSlugEdits = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/issues/{key}/artifacts/{slug}/edits",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Apply edit ops with an optional optimistic-concurrency precondition to an issue document, by slug or unambiguous filename. A batch that is not a person's own and drops or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, an edit of a retired document, which only its slug finds, 409 DOCUMENT_RETIRED, and one of the issue's decisions document once it is retired 409 DECISIONS_ARE_NODES, as POST /api/v1/artifacts/{id}/edits answers them." +
		" If a concurrent browser deletion removes the edit before Dispatch renders the version, the whole " +
		"batch returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing. If Dispatch detects the loss " +
		"after commit when it publishes the edit, the batch returns 200 with the lost operation indexes in " +
		"lost_ops. An edit that would leave the document's live state past the items ygo decodes in one " +
		"update rebuilds the stored history and applies the edit, or is 413 CAP_EXCEEDED with the cause and " +
		"the next step, as POST /api/v1/artifacts/{id}/edits answers it.",
	Handler:       (*core.Server).EditArtifact,
	Successor:     core.DeletedFor(http.MethodPost, "/artifacts/{id}/edits"),
	WriteClass:    core.ScopeProjectForAPI,
	WritesContent: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.EditArtifactResponse{}, Request: core.EditArtifactInput{}, Advice: displaymodel.WriteAdvice{},
		Refusals: []core.RouteAnswer{
			{Status: http.StatusConflict, Body: core.EditPreconditionError{}},
			{Status: http.StatusConflict, Body: core.EditLostError{}},
			{Status: http.StatusConflict, Body: core.AmbiguousTargetError{}},
		},
	},
})
