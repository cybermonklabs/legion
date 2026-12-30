package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(base *core.Server) core.RouteRow {
	s := &server{Server: base}
	row := codegraphAdminWrite("codegraph-fetch-probes", "Request a scheduler fetch probe of an enabled test source on the named worker. The response names the queued Job.", codegraphProbeInput{}, s.requestCodegraphProbe)
	row.Shape = core.RouteShape{Status: http.StatusAccepted, Response: codegraphProbeReceipt{}}
	return row
})
