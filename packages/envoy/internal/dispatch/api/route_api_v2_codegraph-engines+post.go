package api

var _ = declareRow(func(s *server) routeRow {
	return codegraphAdminWrite("codegraph-engines", "Register resolved CodeGraph release metadata and settings as a preparing engine in the selected scope.", codegraphEngineInput{}, s.addCodegraphEngine)
})
