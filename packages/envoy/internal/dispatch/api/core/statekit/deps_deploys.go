package statekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/resultkit"
)

type DeploysDeps struct {
	DeployRecorderRows   resultkit.DeployRecorderRows
	DeployRecorderOrigin int64
}
