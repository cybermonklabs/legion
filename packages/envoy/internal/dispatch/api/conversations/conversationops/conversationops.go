// Package conversationops declares the operations of the conversations module: what /api/v2 takes and
// answers about a comment.
package conversationops

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const Module = "conversations"

var Operations = routing.NewSet(Module, routing.Policy{})
