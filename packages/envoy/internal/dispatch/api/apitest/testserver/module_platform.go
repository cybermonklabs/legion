//go:build testhooks

package testserver

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/events", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/events"}, {Target: "/api/v2/events?after=3&limit=5&offset=2"}, {Target: "/api/v2/events?sort=-id&limit=5"},
			{Target: "/api/v2/events?issue=" + w.Parent}, {Target: "/api/v2/events?artifact=" + w.handbook},
		}
	}},
})
