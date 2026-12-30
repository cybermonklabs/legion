package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return codegraphAdminWrite("codegraph-engines", "Register resolved CodeGraph release metadata and settings as a preparing engine in the selected scope.", codegraphEngineInput{}, s.addCodegraphEngine)
})
