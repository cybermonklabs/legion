package apicode

import "net/http"

var (
	FolderCycle      = v2Only("FOLDER_CYCLE", http.StatusConflict, "The write would file a folder in itself or in a folder inside it.")
	FolderIntoItself = shared("folder moved into itself or a folder inside it", FolderCycle)
)
