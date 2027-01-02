package api

import (
	"net/http"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

var goingReadSources = sync.OnceValue(func() map[string]goingkit.GoingReadRows {
	members := slices.Clone(graph.ReferenceReadRoutes)
	for _, read := range graph.ReferenceReadRoutesV2 {
		members = append(members, read.Route)
	}
	return apigoing.GoingReadSourcesOf((&server{Server: &core.Server{}}).routes(), goingAgentReadRoute,
		map[string][]string{"/api/v2/reference-reads": members})
})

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

func goingMounted(method, pattern string) bool {
	return goingAgentReads()[[2]string{method, pattern}]
}
