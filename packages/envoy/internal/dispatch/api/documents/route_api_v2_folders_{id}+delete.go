package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/folders/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Delete a folder, a bearer naming its session in actor. No document is deleted: each document and " +
			"folder filed directly in it moves up to the folder above it, or to the top of the list where the folder " +
			"stood at the top, with what it holds, and keeps its address, versions and links. Whoever may upload a " +
			"document to the issue may delete its folders. Answers 200 {folder, parent_id, moved_folders, " +
			"moved_documents}: the folder as it stood, the folder they moved to, and the ids of the folders and documents " +
			"that moved, and appends folder.removed, an event that wakes nobody. 404 FOLDER_NOT_FOUND for an id that no " +
			"live folder has, a folder deleted before included, or whose issue the caller may not see; 409 ISSUE_CLOSED " +
			"for a folder of a closed issue.",
		Handler:  (&Server{Server: s}).deleteFolderV2,
		Resource: "folders", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: FolderRemovalV2{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathFolder, HidesRow: MissingFolderV2,
		IDs:      &routing.IDRoute{Reason: "a folder id, a uuid that no prefix names"},
		Refusals: folderWriteRefusals,
	}
})
