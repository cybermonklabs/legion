package apicode

import "net/http"

var (
	InvalidFolder      = v2Only("INVALID_FOLDER", http.StatusBadRequest, "The folder write is not valid: a name that is empty, too long or holds a control character, a document whose address is past the graph's bound, or something that is no document of the issue.")
	FolderWriteInvalid = shared("folder write invalid", InvalidFolder)
)
