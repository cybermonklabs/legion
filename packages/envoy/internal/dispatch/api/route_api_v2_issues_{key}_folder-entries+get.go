package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/folder-entries", Auth: authAny,
		Read: artifactIncludeRead,
		Description: "List an issue's folders and standing artifacts inside one folder (or at top level when " +
			"folder is empty) as one paginated collection, folders first by creation time then artifacts oldest " +
			"first. " + artifactRowText + " " + artifactIncludeText + " " +
			includedPageLimitText(v2ArtifactList, folderEntriesV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND, 404 FOLDER_NOT_FOUND, 400 INVALID_FOLDER.",
		Handler:  s.listIssueFolderEntriesV2,
		Resource: "folder-entries", Kind: kindCollection, Key: "{id}",
		Query:    folderEntriesV2Query{},
		List:     v2ArtifactList,
		Shape:    routeShape{Status: http.StatusOK, Response: page[folderEntryV2]{}},
		Refusals: documentRefusals(listRefusals(issueMissingRefusal, folderMissingRefusal, folderInvalidRefusal)...),
	}
})
