//go:build basebuild

package main

import "github.com/sjawhar/envoy/internal/dispatch/events"

// testRetirements is the broker this package's basebuild tests retire documents through
// (docs.RetireDocument): one with no timer, as a caller outside a serving process holds.
var testRetirements = events.NewBroker()
