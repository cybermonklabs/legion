//go:build !testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

const ciIntakeTestHooksBuilt = false

func ciIntakeTestOptions(bootConfig) []delivery.CIIntakeOption { return nil }
