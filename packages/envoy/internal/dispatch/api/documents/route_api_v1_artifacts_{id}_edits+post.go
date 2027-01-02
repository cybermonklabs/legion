package documents

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostV1ArtifactsIdEdits = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/edits",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Apply quote-anchored edit ops with an optional optimistic-concurrency precondition. A batch that is not a person's own (one whose credential does not hold the person scope: an agent's session, a pod's service account, the deployment's shared token) whose result drops the block of an answered ask, or retypes it, is 409 ANSWERED_ASK_KEPT, quoting each such ask's question and naming its node and its block's address, and writes nothing; a person's own, at a browser or through a token of theirs that holds the person scope, is taken. An edit of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; one of an issue's decisions document once it is retired is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
		" The id must be a UUID. An edit returns 400 INVALID_ASK_BLOCK if it adds or changes an ask that " +
		"lacks the required paragraphs or that settlement cannot read. An ask must have one or more " +
		"paragraphs followed by at most one bullet list. An unchanged ask does not cause this refusal. An " +
		"added or changed check block that breaks a ci_check or ci_repo rule returns 400 INVALID_CI_CHECK. If a " +
		"concurrent browser deletion removes the edit before Dispatch renders the version, the whole batch " +
		"returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing. If Dispatch detects the loss after " +
		"commit when it publishes the edit, the batch returns 200 with the lost operation indexes in " +
		core.RouteDescriptionNumbers.Sprintf("lost_ops. Dispatch refuses a batch if its combined insert and replacement Markdown exceeds %d weighted elements. ",
			pmdoc.MaxDocumentElements) +
		fmt.Sprintf("It refuses an edit if the Markdown that GET .../text returns would exceed %d MiB ", pmdoc.MaxDocumentBytes>>20) +
		"and be longer than before. It also refuses an increase in rendered Markdown weight if the result " +
		core.RouteDescriptionNumbers.Sprintf("exceeds %d weighted elements. ", pmdoc.MaxDocumentElements) +
		"These Markdown size refusals return 413 CAP_EXCEEDED, put the reason in error and write nothing. " +
		editDecodeCapDescription + " Other decode-cap refusals return 413 CAP_EXCEEDED and write nothing. " +
		core.PlanDocumentWriteText("An edit of") + " " +
		core.PointerIndexOwedDescription,
	Handler:       func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).EditArtifact(w, r) },
	OwnerRules:    []store.OwnerRule{store.OwnerWeighsRelatedTerms, store.OwnerPicksSearchCandidates, store.OwnerWalksMeaningVectors},
	Successor:     core.SuccessorIs(http.MethodPost, "/artifacts/{id}/edits"),
	WriteClass:    routing.ScopeProject,
	WritesContent: true,
	ID:            &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: EditArtifactResponse{}, Request: documentkit.EditArtifactInput{}, Advice: displaymodel.WriteAdvice{},
		Refusals: []routing.StatusBody{
			{Status: http.StatusConflict, Body: core.EditPreconditionError{}},
			{Status: http.StatusConflict, Body: core.EditLostError{}},
			{Status: http.StatusConflict, Body: core.AmbiguousTargetError{}},
		},
	},
})
