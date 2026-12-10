package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/folders/{id}/parent", Auth: authAny,
		Description: "Move a folder under another live folder of the same issue or to top level with parent_id null " +
			"(the person scope). Refuses moving into itself, a descendant or another issue's folder with " +
			"400 INVALID_FOLDER. Appends folder.moved when the parent changes; a no-op move writes nothing " +
			"and appends no event. 404 FOLDER_NOT_FOUND, 409 ISSUE_CLOSED.",
		Handler:  s.moveFolderV2,
		Resource: "parent", Kind: kindSingleton,
		Body:        requestBody{Kind: bodyJSON, Type: moveFolderInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: folderV2{}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathFolder,
		IDs: &idRoute{Reason: "a folder id"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, folderMissingRefusal, issueClosedRefusal, folderInvalidRefusal,
		},
	}
})
