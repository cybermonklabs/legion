// Package asks declares the operations on Dispatch's asks. An ask is a question that an agent puts to a
// person, with its answer. Package asks of internal/dispatch/api holds the handlers (AskOperations).
package asks

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// Operations is the module's set.
var Operations = routing.NewSet("asks", routing.Policy{})
