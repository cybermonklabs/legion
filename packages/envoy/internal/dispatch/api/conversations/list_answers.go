package conversations

import (
	"net/http"
)

const (
	commentListV2Route = http.MethodGet + " /api/v2/issues/{key}/comments"
)
