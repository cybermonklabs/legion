//go:build !testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/cievents"

func ciRepairWaits(bootConfig) cievents.Waits { return cievents.DefaultWaits }
