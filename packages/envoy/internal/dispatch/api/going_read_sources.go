package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var goingReadSources = sync.OnceValue(func() map[string]core.GoingReadRows {
	return core.GoingReadSourcesOf((&server{Server: &core.Server{}}).routes(), goingAgentReadRoute)
})
