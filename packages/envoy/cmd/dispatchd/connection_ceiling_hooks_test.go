//go:build testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/testlimits"

func poolBudget(ceiling serverCeiling) (int, error) {
	return testlimits.PoolBudget(ceiling.maxConnections, ceiling.reserved)
}
