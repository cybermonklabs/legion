// Package legion declares the calls that Legion's daemon makes about the agents of an issue and their
// work. Package issues of internal/dispatch/api holds the handlers.
package legion

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// Operations is the module's set.
var Operations = routing.NewSet("legion", routing.Policy{})
