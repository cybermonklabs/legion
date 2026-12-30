package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	row := codegraphAdminWrite("codegraph-test-holds", "Set a deadline for a hold on an exact CodeGraph test chain or disposable test engine.", codegraphHoldInput{}, s.setCodegraphHold)
	row.Refusals = append(row.Refusals, codegraphTestBucketsRefusal)
	return row
})
