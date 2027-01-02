package issuekit

import (
	"net/http"
)

const (
	commentListRoute = http.MethodGet + " /api/v1/issues/{key}/comments"
)
