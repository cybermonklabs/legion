//go:build testhooks

package apitest

const (
	LatestReportReadRow   = "GET /api/v2/issues/{key}/runs/{run}/report"
	ReceiptReportReadRow  = "GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}"
	InternalReportReadRow = "GET /api/internal/issues/{key}/runs/{run}/reports/{receipt}"
)

const DurableReportBind = "?report_write_route=reports"
