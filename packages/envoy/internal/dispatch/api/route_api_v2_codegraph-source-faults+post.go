package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return codegraphAdminWrite("codegraph-source-faults", "Set a fault on an enrolled CodeGraph test source.", codegraphFaultInput{}, s.faultCodegraphSource)
})
