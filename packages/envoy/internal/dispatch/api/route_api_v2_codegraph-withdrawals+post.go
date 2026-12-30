package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	return codegraphAdminWrite("codegraph-withdrawals", "Request withdrawal of a generation from the selected CodeGraph scope.", codegraphWithdrawal{}, s.withdrawCodegraphGeneration)
})
