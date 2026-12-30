package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/artifacts/{id}/rebuilds", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Rebuild a document history ygo cannot load (the person scope) {markdown?}: the history is replaced " +
			"by one seed update from the latest saved version, or from the markdown given, which writes a version and " +
			"appends artifact.version where it differs from that version. Answers 200 the report {head, " +
			"removed_checkpoints, removed_snapshots, removed_updates, source_version, validation_error}. A document a room " +
			"holds open is 409 DOCUMENT_LIVE, one whose history loads 409 DOCUMENT_LOADS, markdown given to a closed issue's " +
			"document 409 ISSUE_CLOSED, a file or an image 400 NOT_DOCUMENT; 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&server{Server: s}).rebuildArtifactV2,
		Resource: "rebuilds", Kind: core.KindCollectionForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: rebuildArtifactInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: docs.RebuildReport{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		WritesContent: true,
		IDs:           v2DocumentIDs(),
		Refusals: core.MarkdownWriteRefusals(
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal,
			core.DocumentServiceDownRefusal, core.DocumentNewerContentRefusal, core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal,
			apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive},
			apicode.Refusal{Condition: apicode.DocumentHistoryLoads, Code: apicode.DocumentLoads},
		),
	}
})
