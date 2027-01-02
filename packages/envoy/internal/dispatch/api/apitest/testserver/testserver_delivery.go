//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

func deliveryTestInput(options apitest.DeliveryTestOptions) delivery.DeliveryDepsInput {
	return delivery.DeliveryDepsInput{
		MergeWindowRepos:     options.MergeWindowRepos,
		ConflictWorker:       options.ConflictWorker,
		MergeWindowQueueCaps: options.MergeWindowQueueCaps,
		Verification:         options.Verification,
	}
}

func deliveryTestDeps(options apitest.DeliveryTestOptions, deps *core.Deps) {
	if options.PageWaits != nil {
		deps.Attributor.WithPageWaits(options.PageWaits)
	}
	if options.NoMergeBot {
		deps.MergeBot = nil
	}
}
