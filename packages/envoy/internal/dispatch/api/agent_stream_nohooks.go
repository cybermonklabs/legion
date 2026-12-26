//go:build !testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

func hookAgentStream(agentstream.Source) (agentStreamHook, bool) { return nil, false }
