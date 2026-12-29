package api

var _ = declareRow(func(s *server) routeRow {
	return codegraphAdminWrite("codegraph-source-faults", "Set a fault on an enrolled CodeGraph test source.", codegraphFaultInput{}, s.faultCodegraphSource)
})
