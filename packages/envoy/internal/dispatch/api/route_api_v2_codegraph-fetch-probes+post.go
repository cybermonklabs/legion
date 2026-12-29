package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	row := codegraphAdminWrite("codegraph-fetch-probes", "Request a scheduler fetch probe of an enabled test source on the named worker. The response names the queued Job.", codegraphProbeInput{}, s.requestCodegraphProbe)
	row.Shape = routeShape{Status: http.StatusAccepted, Response: codegraphProbeReceipt{}}
	return row
})
