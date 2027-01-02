//go:build testhooks

package sight_test

import "github.com/cybermonklabs/legion/dispatch/internal/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/deploys",
	"POST /api/v2/deploys",
})
