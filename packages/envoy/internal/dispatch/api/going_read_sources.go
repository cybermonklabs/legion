package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

var goingReadSources = sync.OnceValue(func() map[string]core.GoingReadRows {
	return apigoing.GoingReadSourcesOf((&server{Server: &core.Server{}}).routes(), goingMounted,
		map[string][]string{"/api/v2/reference-reads": graph.ReferenceReadRoutes})
})

var goingAgentReads = sync.OnceValue(func() map[[2]string]bool {
	catalogue, err := BuildGoingAPI()
	if err != nil {
		panic("api: the route table holds a row the command bar's catalogue cannot hold: " + err.Error())
	}
	return catalogue.Mounts()
})

func goingMounted(method, pattern string) bool {
	return goingAgentReads()[[2]string{method, pattern}]
}
