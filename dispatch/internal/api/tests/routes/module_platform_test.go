//go:build testhooks

package routes_test

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/v2/request-keys/{key}/received": "private, no-store",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/me/push-subscriptions": {postCall: noObject},
})
