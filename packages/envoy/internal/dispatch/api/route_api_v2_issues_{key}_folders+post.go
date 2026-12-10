package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/folders", Auth: authAny,
		Description: "Create a folder under an issue, optionally nested under parent_id (the person scope). " +
			"Appends folder.created on the issue and answers 201 with the folder. " +
			"400 INVALID_FOLDER for an empty or overlong name, malformed parent_id or another issue's folder; " +
			"404 ISSUE_NOT_FOUND, 404 FOLDER_NOT_FOUND; 409 ISSUE_CLOSED.",
		Handler:  s.createFolderV2,
		Resource: "folders", Kind: kindCollection, Key: "{id}",
		Body:        requestBody{Kind: bodyJSON, Type: createFolderInput{}},
		Shape:       routeShape{Status: http.StatusCreated, Response: folderV2{}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathIssue,
		Replay: replayKeptOrRecovered(s, s.replayFolderCreate),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal, folderMissingRefusal, folderInvalidRefusal,
		},
	}
})
