package apicode

import (
	"net/http"
)

var (
	SourceAccess   = v2Only("SOURCE_ACCESS", http.StatusConflict, "Dispatch cannot read the source's repository on GitHub: the GitHub App has no key, is not installed there, cannot read its contents, or the branch does not exist.")
	SourceInput    = v2Only("SOURCE_INPUT", http.StatusBadRequest, "A source's input is invalid: for example an architecture or spec source names no branch, or a source's repository or the delivery settings' deploy_repo is not written as owner/name.")
	SourceNotFound = both("SOURCE_NOT_FOUND", http.StatusNotFound, "The project has no architecture or spec source configured, or none from the repository the request names.")
)
