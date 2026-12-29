package apicode

import (
	"net/http"
)

var (
	DeployCommitUnknown = both("DEPLOY_COMMIT_UNKNOWN", http.StatusBadRequest)
	DeployInput         = both("DEPLOY_INPUT", http.StatusBadRequest)
	DeployNotNewest     = both("DEPLOY_NOT_NEWEST", http.StatusConflict)
)
