package api

var _ = declareRow(func(s *server) routeRow {
	row := codegraphAdminWrite("codegraph-test-holds", "Set a deadline for a hold on an exact CodeGraph test chain or disposable test engine.", codegraphHoldInput{}, s.setCodegraphHold)
	row.Refusals = append(row.Refusals, codegraphTestBucketsRefusal)
	return row
})
