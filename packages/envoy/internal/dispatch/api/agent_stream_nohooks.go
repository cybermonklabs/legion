//go:build !testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

// hookAgentStream answers nil and false: the production build has no in-process source a test hook
// publishes into.
func hookAgentStream(agentstream.Source) (agentStreamHook, bool) { return nil, false }
