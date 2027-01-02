package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/rebuilds", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Rebuild a document history ygo cannot load (the person scope) {markdown?}: the history is replaced " +
			"by one seed update from the markdown given, which writes a version and appends artifact.version where it " +
			"differs from the latest saved version; else from the stored updates, with every edit that Dispatch could add " +
			"to the text, where they still give a document that Dispatch can read and store; else from the latest saved " +
			"version, and later edits are gone. Answers 200 the report {head, removed_checkpoints, removed_snapshots, " +
			"removed_updates, source, source_version, validation_error}; source is stored_updates, saved_version or " +
			"markdown. A document rebuilt from its stored edits gets its version at its next settlement, so source_version " +
			"names the latest version saved before the rebuild. A document that a room holds open, unless only an agent's " +
			"edit keeps it open, or that a process of another build may hold during a deploy, is 409 DOCUMENT_LIVE; an element that only a newer build knows is 409 " +
			"DOC_NEWER_CONTENT until a build that knows it serves again; one whose history loads 409 DOCUMENT_LOADS, markdown given to a closed issue's " +
			"document 409 ISSUE_CLOSED, a file or an image 400 NOT_DOCUMENT; 404 ARTIFACT_NOT_FOUND.",
		Going:    goingapi.Declared{Row: "Rebuild the history of", Words: map[string]string{"delete_count": "count of deletes", "markdown": "text"}, Example: "rebuild the history of the spec"},
		Handler:  (&Server{Server: s}).rebuildArtifactV2,
		Resource: "rebuilds", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: rebuildArtifactInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: docs.RebuildReport{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		WritesContent: true,
		IDs:           documentkit.V2DocumentIDs(),
		Refusals: core.RetiredWriteRefusals(core.MarkdownWriteRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal, core.OwnerBusyRefusal,
			core.DocumentServiceDownRefusal, core.DocumentNewerContentRefusal, core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal,
			core.PointerIndexOwedRefusal,
			apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive},
			apicode.Refusal{Condition: apicode.DocumentHistoryLoads, Code: apicode.DocumentLoads},
		)...)...),
		RefusalForm: routing.RefusalProblem,
	}
})
