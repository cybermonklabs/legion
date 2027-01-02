// Package issues declares the operations of Dispatch's API on issues.
package issues

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// Operations is the module's set.
var Operations = routing.NewSet("issues", routing.Policy{Resource: "issues", Versions: routing.OnlyV2})
