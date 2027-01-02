package apicode

import (
	"net/http"
)

var (
	DeployCommitUnknown       = both("DEPLOY_COMMIT_UNKNOWN", http.StatusBadRequest, "The deploy's repository holds no such commit.")
	DeployInput               = both("DEPLOY_INPUT", http.StatusBadRequest, "The deploy's input is invalid: for example its repo is not owner/repo, its program is not 1 to 64 lowercase letters, digits or hyphens, its commit is not a commit id, or its generation or image digest is malformed.")
	DeployNotNewest           = both("DEPLOY_NOT_NEWEST", http.StatusConflict, "The deploy is older than its program's current deploy, or the deploys of its repository are closed to the caller.")
	DeployReceiptForbidden    = both("DEPLOY_RECEIPT_FORBIDDEN", http.StatusForbidden, "The caller is not the configured deploy recorder of the repository and program that the deploy names.")
	DeployReceiptInvalid      = both("DEPLOY_RECEIPT_INVALID", http.StatusBadRequest, "The Apply receipt has an invalid identifier, record_key or archive_digest, names an origin repository that this deployment does not accept, accompanies a deploy with a generation or without a completion time, or asks to adopt a deploy row that does not exist or cannot be adopted.")
	DeployReceiptConflict     = both("DEPLOY_RECEIPT_CONFLICT", http.StatusConflict, "The Apply receipt's durable key is already stored with other facts.")
	DeployReceiptsNotAdmitted = both("DEPLOY_RECEIPTS_NOT_ADMITTED", http.StatusConflict, "This deployment does not admit Apply receipts yet.")
)
