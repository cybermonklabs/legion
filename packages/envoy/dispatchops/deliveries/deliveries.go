// Package deliveries declares the operations on deliveries: a delivery is one comment on its way to one receiver.
package deliveries

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// Operations is the module's set.
var Operations = routing.NewSet("deliveries", routing.Policy{})
