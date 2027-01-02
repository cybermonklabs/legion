//go:build testhooks

package testserver

import (
	"net/url"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/agents/{session_id}/answers", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/agents/" + apitest.AsOfListenerSession + "/answers?" + url.Values{"from": {w.since}}.Encode()
		return []apitest.AsOfRead{{Target: list}, {Target: list + "&limit=1&offset=1"}}
	}},
})
