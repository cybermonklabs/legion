//go:build testhooks

package main

import "github.com/cybermonklabs/legion/dispatch/internal/testlimits"

func poolBudget(ceiling serverCeiling) (int, error) {
	return testlimits.PoolBudget(ceiling.maxConnections, ceiling.reserved)
}
