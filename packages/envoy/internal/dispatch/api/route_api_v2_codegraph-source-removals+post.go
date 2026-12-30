package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return codegraphAdminWrite("codegraph-source-removals", "Remove a repository from the selected CodeGraph source list.", codegraphSourceRemoval{}, s.removeCodegraphSource)
})
