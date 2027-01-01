//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
)

type DeploysTestOptions struct {
	DeployRecorderRows   core.DeployRecorderRows
	DeployRecorderOrigin int64
}

func deploysTestInput(options DeploysTestOptions) delivery.DeploysDepsInput {
	return delivery.DeploysDepsInput{
		DeployRecorderRows:   options.DeployRecorderRows,
		DeployRecorderOrigin: options.DeployRecorderOrigin,
	}
}
