package apicode

import "net/http"

var (
	FolderTooDeep   = v2Only("FOLDER_TOO_DEEP", http.StatusConflict, "The write would put a folder more than 8 levels below the top of the list.")
	FolderPastDepth = shared("folder past the depth bound", FolderTooDeep)
)
