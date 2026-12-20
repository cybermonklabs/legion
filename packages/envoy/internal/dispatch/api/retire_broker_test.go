package api

import "github.com/sjawhar/envoy/internal/dispatch/events"

// testRetirements is the broker this package's tests retire documents through
// (docs.RetireDocument, ConvertPremortem): one with no timer, as a caller outside a serving
// process holds.
var testRetirements = events.NewBroker()
