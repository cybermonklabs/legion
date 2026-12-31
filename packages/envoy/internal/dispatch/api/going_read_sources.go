package api

import (
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var goingReadSources = sync.OnceValue(func() map[string]core.GoingReadRows {
	return core.GoingReadSourcesOf((&server{Server: &core.Server{}}).routes(), goingAgentReadRoute)
})

// goingAgentReads are the routes the command bar reads: the GET operations of its catalogue, which
// are what its read mux mounts.
var goingAgentReads = sync.OnceValue(func() map[[2]string]bool {
	catalogue, err := BuildGoingAPI()
	if err != nil {
		panic("api: the route table holds a row the command bar's catalogue cannot hold: " + err.Error())
	}
	return catalogue.Mounts()
})

func goingAgentReadRoute(pattern string) bool {
	return goingAgentReads()[[2]string{http.MethodGet, pattern}]
}
