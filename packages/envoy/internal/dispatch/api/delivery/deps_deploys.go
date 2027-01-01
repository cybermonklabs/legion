package delivery

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type DeploysDepsInput struct {
	DeployRecorderRows   core.DeployRecorderRows
	DeployRecorderOrigin int64
}
