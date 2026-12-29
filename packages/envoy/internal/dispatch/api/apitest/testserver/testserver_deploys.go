//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type deploysTestOptions struct {
	DeployRecorderRows api.DeployRecorderRows
}

func deploysTestInput(options deploysTestOptions) api.DeploysDepsInput {
	return api.DeploysDepsInput{DeployRecorderRows: options.DeployRecorderRows}
}
