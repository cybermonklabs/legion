package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/folders/{id}", Auth: authAny,
		Description: "Rename a folder (the person scope). Appends folder.renamed on the folder's issue when " +
			"the name changes; a no-op rename writes nothing and appends no event. " +
			"400 INVALID_FOLDER, 404 FOLDER_NOT_FOUND, 409 ISSUE_CLOSED.",
		Handler:  s.renameFolderV2,
		Resource: "folders", Kind: kindItem, Key: "{id}",
		Body:        requestBody{Kind: bodyJSON, Type: renameFolderInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: folderV2{}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathFolder,
		IDs: &idRoute{Reason: "a folder id"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, folderMissingRefusal, issueClosedRefusal, folderInvalidRefusal,
		},
	}
})
