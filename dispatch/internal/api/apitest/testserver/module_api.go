//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/me/inbox", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v2/me/inbox" }), Window: apitest.MeInboxWindow},
})
