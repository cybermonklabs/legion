//go:build !race && testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

func init() {
	routeXidWindowTable = append(routeXidWindowTable, routeXidWindowCase{
		name: "the design gates route replacing a stored set", route: "PUT /api/v1/issues/{key}/design-gates (putIssueDesignGates)",
		ready: readyDesignGatesReplacingASet, window: xidwindowtest.XidWindowOf(3,
			"the delete of the stored gate the publish no longer names, the insert of the publication that upserts the gate it names and appends the design-gate change, and the COMMIT ending them"),
	})
}
