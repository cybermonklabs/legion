//go:build testhooks

package apitest

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	CiJobRepository = "example-org/example-repo"
)

var HeadRuleVerification = CiCheckBlock("k1", `negative_control="A build whose server does not build."`)

type HeadRuleRig struct {
	Handler  http.Handler
	Database *store.Store
	Issue    string
}
