//go:build testhooks

package testserver

import (
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/issues/{key}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		include := "include=blocks,comment_count,open_asks,children,progress,approval_gate"
		return []apitest.AsOfRead{
			{Target: "/api/v2/issues/" + w.Parent},
			{Target: "/api/v2/issues/" + w.Parent + "?" + include},
			{Target: "/api/v2/issues/" + w.child + "?exclude=artifacts"},
			{Target: "/api/v2/issues/" + w.other + "?exclude=artifacts&" + include},
		}
	}},
	{Route: "GET /api/v2/issues", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/issues?project=" + apitest.AsOfProject},
			{Target: "/api/v2/issues?advances=" + apitest.AsOfKeptPriority},
			{Target: "/api/v2/issues?" + url.Values{"ref": {apitest.AsOfExternalRef}}.Encode()},
			{Target: "/api/v2/issues?sort=rank&open=true&limit=1&offset=1"},
		}
	}},
	{Route: "GET /api/v2/issues/{key}/events", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		log := "/api/v2/issues/" + w.Parent + "/events"
		return []apitest.AsOfRead{{Target: log}, {Target: log + "?sort=-seq&limit=3&offset=2"}}
	}},
	{Route: "GET /api/v2/issues/{key}/runs", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v2/issues/" + w.Parent + "/runs" })},
	{Route: "GET /api/v2/projects/{key}/issues", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/projects/" + apitest.AsOfProject + "/issues"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?status=triage&priority=none"}, {Target: list + "?parent=" + w.Parent}}
	}},
})
