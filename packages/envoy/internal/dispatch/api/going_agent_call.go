package api

import "github.com/sjawhar/envoy/internal/dispatch/goingtools"

func goingAgentReadRoute(pattern string) bool {
	return goingtools.AgentReadRoute(pattern) || pattern == goingtools.DocumentVersion
}
