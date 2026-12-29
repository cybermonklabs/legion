package api

import "github.com/sjawhar/envoy/internal/dispatch/codegraphsched"

var _ = declareRow(func(s *server) routeRow {
	return codegraphAdminWrite("codegraph-engine-activations", "Activate a CodeGraph engine in the selected scope.", codegraphEngineSelection{}, s.changeCodegraphEngine((*codegraphsched.Admin).ActivateEngine))
})
