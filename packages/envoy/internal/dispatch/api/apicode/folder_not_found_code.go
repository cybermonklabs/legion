package apicode

import "net/http"

var (
	FolderNotFound = v2Only("FOLDER_NOT_FOUND", http.StatusNotFound, "No live folder of the issue has the id: a folder of another issue, a deleted one and one the caller may not see read alike.")
	FolderMissing  = shared("folder missing", FolderNotFound)
)
