//go:build testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

// hookAgentStream is source as the in-process source a test hook publishes into, and true, when
// source is one (agentstream.Memory); a relay that takes frames from sessions is not.
func hookAgentStream(source agentstream.Source) (agentStreamHook, bool) {
	if memory, ok := source.(*agentstream.Memory); ok {
		return memory, true
	}
	return nil, false
}
