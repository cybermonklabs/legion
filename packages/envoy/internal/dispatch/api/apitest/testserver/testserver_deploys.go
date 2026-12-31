//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type DeploysTestOptions struct {
	DeployRecorderRows   core.DeployRecorderRows
	DeployRecorderOrigin int64
}

func deploysTestInput(options DeploysTestOptions) api.DeploysDepsInput {
	return api.DeploysDepsInput{
		DeployRecorderRows:   options.DeployRecorderRows,
		DeployRecorderOrigin: options.DeployRecorderOrigin,
	}
}
