//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

type DeploysTestOptions struct {
	DeployRecorderRows core.DeployRecorderRows
}

func deploysTestInput(options DeploysTestOptions) delivery.DeploysDepsInput {
	return delivery.DeploysDepsInput{DeployRecorderRows: options.DeployRecorderRows}
}
