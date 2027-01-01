package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type DeploysDepsInput struct {
	DeployRecorderRows   core.DeployRecorderRows
	DeployRecorderOrigin int64
}
