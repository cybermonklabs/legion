package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return codegraphAdminWrite("codegraph-engine-activations", "Activate a CodeGraph engine in the selected scope.", codegraphEngineSelection{}, s.changeCodegraphEngine((*codegraphsched.Admin).ActivateEngine))
})
