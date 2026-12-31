//go:build testhooks

package apitest

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	DismissedScaleSession = "01a1058e-f14f-7684-87eb-3dc885955552"
	DismissedScaleLogin   = "alice"
)

const (
	DismissedScalePileAge = 100_000
)

const (
	DismissedScalePileLabel = "dismissed"
)

type DismissedScaleShape struct {
	Name             string
	Handler          http.Handler
	Database         *store.Store
	Trace            *DismissedScaleTrace
	Issue            string
	DismissedReplies int
	DismissedAgents  int
}
