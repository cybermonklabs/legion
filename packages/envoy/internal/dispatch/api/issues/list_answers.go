package issues

import (
	"net/http"
)

const (
	eventFeedRoute = http.MethodGet + " /api/v1/issues/{key}/events"
)
