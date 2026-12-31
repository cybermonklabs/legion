//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type DeploysTestOptions struct {
	DeployRecorderRows core.DeployRecorderRows
}

func deploysTestInput(options DeploysTestOptions) api.DeploysDepsInput {
	return api.DeploysDepsInput{DeployRecorderRows: options.DeployRecorderRows}
}
