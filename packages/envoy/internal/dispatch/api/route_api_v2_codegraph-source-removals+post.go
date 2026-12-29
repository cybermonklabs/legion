package api

var _ = declareRow(func(s *server) routeRow {
	return codegraphAdminWrite("codegraph-source-removals", "Remove a repository from the selected CodeGraph source list.", codegraphSourceRemoval{}, s.removeCodegraphSource)
})
