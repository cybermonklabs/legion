package delivery

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

type DeploysDepsInput struct {
	DeployRecorderRows   core.DeployRecorderRows
	DeployRecorderOrigin int64
}
