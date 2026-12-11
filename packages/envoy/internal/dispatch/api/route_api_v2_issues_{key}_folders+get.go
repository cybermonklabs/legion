package api

import "net/http"

var v2FolderList = listBounds{}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/folders", Auth: authAny,
		Read: readNoHistory,
		Description: "List an issue's live folders, oldest first. " +
			"{items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueFoldersV2,
		Resource: "folders", Kind: kindCollection, Key: "{id}",
		Query:    folderListV2Query{},
		List:     v2FolderList,
		Shape:    routeShape{Status: http.StatusOK, Response: page[folderV2]{}},
		Refusals: listRefusals(issueMissingRefusal),
	}
})
