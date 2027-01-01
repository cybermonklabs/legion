//go:build !testhooks

package main

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/testlimits"
)

func poolBudget(ceiling serverCeiling) (int, error) {
	if ceiling.maxConnections-ceiling.reserved >= testlimits.FullSizeServerConnections {
		return 0, nil
	}
	return 0, errors.New("the tests were built without -tags testhooks, so their server takes no pool budget")
}
