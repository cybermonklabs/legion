package apicode

import (
	"net/http"
)

var (
	DeployCommitUnknown       = both("DEPLOY_COMMIT_UNKNOWN", http.StatusBadRequest)
	DeployInput               = both("DEPLOY_INPUT", http.StatusBadRequest)
	DeployNotNewest           = both("DEPLOY_NOT_NEWEST", http.StatusConflict)
	DeployReceiptForbidden    = both("DEPLOY_RECEIPT_FORBIDDEN", http.StatusForbidden)
	DeployReceiptInvalid      = both("DEPLOY_RECEIPT_INVALID", http.StatusBadRequest)
	DeployReceiptConflict     = both("DEPLOY_RECEIPT_CONFLICT", http.StatusConflict)
	DeployReceiptsNotAdmitted = both("DEPLOY_RECEIPTS_NOT_ADMITTED", http.StatusConflict)
)
