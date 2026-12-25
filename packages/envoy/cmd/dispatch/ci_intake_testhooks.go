//go:build testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

const ciIntakeTestHooksBuilt = true

func ciIntakeTestOptions(boot bootConfig) []delivery.CIIntakeOption {
	if !boot.CIIntakeShortHolds {
		return nil
	}
	return []delivery.CIIntakeOption{delivery.WithShortCIIntakeTestHolds()}
}
