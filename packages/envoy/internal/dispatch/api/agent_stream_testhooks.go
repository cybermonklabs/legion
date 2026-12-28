//go:build testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

func hookAgentStream(source agentstream.Source) (agentStreamHook, bool) {
	if memory, ok := source.(*agentstream.Memory); ok {
		return memory, true
	}
	return nil, false
}
