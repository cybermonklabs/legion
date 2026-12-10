package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/folders/{id}", Auth: authAny,
		Description: "Delete a folder alone (the person scope): states the folder node gone, reparents only " +
			"its direct child folders and direct placed artifacts to its parent (or top level), keeps every " +
			"deeper relationship and deletes no document or nested folder, and appends folder.removed on the " +
			"issue. 404 FOLDER_NOT_FOUND, 409 ISSUE_CLOSED.",
		Handler:  s.deleteFolderV2,
		Resource: "folders", Kind: kindItem, Key: "{id}",
		Shape:       routeShape{Status: http.StatusOK, Response: folderRemovedV2{}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathFolder,
		IDs: &idRoute{Reason: "a folder id"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, folderMissingRefusal, issueClosedRefusal,
		},
	}
})
