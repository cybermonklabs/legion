package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	row := codegraphAdminWrite("codegraph-test-hold-clears", "Clear a hold on an exact CodeGraph test chain or test engine.", codegraphsched.HoldScope{}, s.clearCodegraphHold)
	row.Refusals = append(row.Refusals, codegraphTestBucketsRefusal)
	return row
})
