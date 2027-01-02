//go:build testhooks

package sight_test

import "github.com/cybermonklabs/legion/dispatch/internal/api/apitest"

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/priorities",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"DELETE /api/v2/priorities/{id}",
	"GET /api/v2/priorities/{id}/acts",
	"GET /api/v2/priorities: the counts alone",
	"PATCH /api/v2/priorities/{id}",
	"POST /api/v2/priorities",
})
