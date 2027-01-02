package documents

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/artifacts/{id}/folder", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: fmt.Sprintf("File a document of an issue in one of the issue's live folders, or at the top of the list "+
			"with folder_id null, a bearer naming its session in actor. A doc, a file and an image are filed alike. The "+
			"document's row, slug, address (ref_key), versions and every link to it stay as they are. Whoever may upload "+
			"a document to the issue may file it. Answers 200 {artifact_id, issue_key, folder_id} and appends "+
			"artifact.placed on the issue, an event that wakes nobody; a write that changes nothing appends no event. A "+
			"document whose address is longer than the graph's bound of %[1]d bytes is 400 INVALID_FOLDER, naming the "+
			"document and the bound, and stays where it is; so is an artifact that is no document of an issue, such as a "+
			"project's document, a query view or a retired document. 404 ARTIFACT_NOT_FOUND, 404 FOLDER_NOT_FOUND for a "+
			"folder_id that no live folder of the document's issue has, 409 ISSUE_CLOSED for a document of a closed issue.",
			graphstore.MaxAddressBytes),
		Handler:  (&Server{Server: s}).placeArtifactV2,
		Resource: "folder", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: placeArtifactInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: ArtifactFolderV2{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs:      documentkit.V2DocumentIDs(),
		Refusals: folderPlacedRefusals,
	}
})
