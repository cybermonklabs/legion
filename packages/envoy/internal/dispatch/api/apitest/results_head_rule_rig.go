//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	CiJobRepository = "example-org/example-repo"
)

var HeadRuleVerification = CiCheckBlock("k1", `negative_control="A build whose server does not build."`)

type HeadRuleRig struct {
	Handler  ProvenDaemon
	Database *store.Store
	Issue    string
}
