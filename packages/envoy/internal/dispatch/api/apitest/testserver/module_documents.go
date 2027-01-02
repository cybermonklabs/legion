//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/artifacts/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/artifacts/" + w.notes},
			{Target: "/api/v2/artifacts/" + w.spec + "?include=text,blocks"},
			{Target: "/api/v2/artifacts/" + w.handbook + "?include=blocks"},
			{Target: "/api/v2/artifacts/" + w.notes + "?version=2&include=text"},
			{Target: "/api/v2/artifacts/" + w.notes + "?version=2&include=blocks,task_identities"},
			{Target: "/api/v2/artifacts/" + w.notes + "?version=3", Missing: true},
			{Target: "/api/v2/artifacts/" + w.Removed, Removed: true},
		}
	}},
	{Route: "GET /api/v2/artifacts/{id}/events", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		log := "/api/v2/artifacts/" + w.handbook + "/events"
		return []apitest.AsOfRead{{Target: log}, {Target: log + "?limit=1&offset=1"}, {Target: log + "?sort=-seq&limit=2"}}
	}},
	{Route: "GET /api/v2/artifacts/{id}/versions", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/artifacts/" + w.notes + "/versions"},
			{Target: "/api/v2/artifacts/" + w.spec + "/versions?sort=-number"},
			{Target: "/api/v2/artifacts/" + w.Removed + "/versions", Removed: true},
		}
	}},
	{Route: "GET /api/v2/issues/{key}/artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/artifacts"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?include=blocks"}, {Target: list + "?include_deleted=true&slug=" + w.notesSlug}, {Target: list + "?limit=2&offset=1"}}
	}, Window: apitest.PageWindow},
	{Route: "GET /api/v2/projects/{key}/artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/projects/" + apitest.AsOfProject + "/artifacts"
		return []apitest.AsOfRead{
			{Target: list}, {Target: list + "?issue=none&include=blocks&slug=" + w.handbookSlug},
			{Target: list + "?include_deleted=true"}, {Target: list + "?limit=1&offset=1"},
		}
	}, Window: apitest.PageWindow},
})
