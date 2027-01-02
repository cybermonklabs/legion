//go:build testhooks

package testserver

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/comments": {Target: "/api/v2/comments?issue=$issue", Statement: apitest.StatementOf(`\bfrom\s+comments\s+listed\b`)},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/comments", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/comments?issue=" + w.Parent
		return []apitest.AsOfRead{{Target: list}, {Target: list + "&include=deliveries"}}
	}},
})
