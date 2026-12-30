package apicode

import (
	"net/http"
)

var (
	DeployCommitUnknown = both("DEPLOY_COMMIT_UNKNOWN", http.StatusBadRequest, "The deploy's repository holds no such commit.")
	DeployInput         = both("DEPLOY_INPUT", http.StatusBadRequest, "The deploy's input is invalid: for example its repo is not owner/repo, its program is not 1 to 64 lowercase letters, digits or hyphens, its commit is not a commit id, or its generation or image digest is malformed.")
	DeployNotNewest     = both("DEPLOY_NOT_NEWEST", http.StatusConflict, "The deploy is older than its program's current deploy.")
)
