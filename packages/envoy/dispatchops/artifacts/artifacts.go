// Package artifacts declares the operations on Dispatch's artifacts: the documents, files and images of an
// issue, of a project or of an agent's conversation.
package artifacts

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// Operations is the module's set.
var Operations = routing.NewSet("artifacts", routing.Policy{})
