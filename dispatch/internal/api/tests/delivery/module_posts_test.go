//go:build testhooks

package delivery_test

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

var _ = apitest.AppendRows(&deliveryRetryRoutes, "deliveryRetryRoutes", apitest.Itself, []string{
	"POST /api/v2/comments/{id}/deliveries",
	"POST /api/v2/messages/{id}/deliveries",
})

var _ = apitest.AddRows(deliveryExemptions, "deliveryExemptions", map[string]string{
	"POST /api/v2/comments/{id}/replies": "a session's reply to a mention: its target names the attempt it answers, " +
		"and it opens no attempt and makes no delivery",
	"POST /api/v2/issues/{key}/notice-comments": "a daemon's notice comment: mentions is declared only to refuse it, " +
		"and the route escapes every party reference in the body so it opens no attempt and makes no delivery",
})

var _ = deliveryIntentRowsByModule.Add("deliveryIntentRowsByModule", map[string]func(rig *inventoryRig) []inventoryRow{
	"posts": func(rig *inventoryRig) []inventoryRow {
		return append(rig.versionRows("v2"), inventoryRow{
			name: "a broadcast to two sessions", routes: []string{"POST /api/v2/broadcasts"},
			prepare: rig.broadcast, status: http.StatusCreated, broadcast: true,
		})
	},
})
