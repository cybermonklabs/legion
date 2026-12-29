package api

var _ = declareRow(func(s *server) routeRow {
	return codegraphAdminWrite("codegraph-withdrawals", "Request withdrawal of a generation from the selected CodeGraph scope.", codegraphWithdrawal{}, s.withdrawCodegraphGeneration)
})
