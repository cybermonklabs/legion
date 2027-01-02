package documents

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/folders/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: fmt.Sprintf("Rename a folder, move it, or both, a bearer naming its session in actor: name is the new "+
			"name, and parent_id the live folder of the same issue to file it in, null for the top of the list; a field "+
			"left out keeps its value. The folder moves with every folder and document inside it, and no document's "+
			"address, versions or links change. Whoever may upload a document to the issue may change its folders. A "+
			"name that is empty after its spaces are trimmed, longer than %[1]d characters or holds a control character "+
			"is 400 INVALID_FOLDER. A move into the folder itself or into a folder inside it is 409 FOLDER_CYCLE, and one "+
			"that would put a folder more than %[2]d levels below the top, counting the deepest folder that moves, is 409 "+
			"FOLDER_TOO_DEEP. Answers 200 the folder and appends folder.renamed for a new name and folder.moved for a new "+
			"place, events that wake nobody; a write that changes nothing appends no event. 404 FOLDER_NOT_FOUND for an "+
			"id that no live folder has or whose issue the caller may not see, and for a parent_id that no live folder of "+
			"the issue has; 409 ISSUE_CLOSED for a folder of a closed issue.", folderNameMax, folderDepthMax),
		Handler:  (&Server{Server: s}).patchFolderV2,
		Resource: "folders", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: PatchFolderInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: FolderV2{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathFolder, HidesRow: MissingFolderV2,
		IDs:      &routing.IDRoute{Reason: "a folder id, a uuid that no prefix names"},
		Refusals: folderChangeRefusals,
	}
})
