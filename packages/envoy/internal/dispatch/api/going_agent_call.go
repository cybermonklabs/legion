package api

func goingAgentReadRoute(pattern string) bool {
	switch pattern {
	case "/api/v1/whoami", "/api/v2/me", "/api/v1/limits", "/api/v2/priorities", "/api/v1/agents",
		"/api/v2/issues", "/api/v2/issues/{key}", "/api/v2/projects/{key}/issues",
		"/api/v2/projects/{key}/architecture",
		"/api/v1/people", "/api/v2/projects", "/api/v2/projects/{key}/labels",
		"/api/v2/issues/{key}/comments", "/api/v2/artifacts/{id}", "/api/v2/search-results",
		"/api/v2/references":
		return true
	case "/api/v2/issues/{key}/asks", "/api/v2/issues/{key}/messages", "/api/v2/issues/{key}/handoffs",
		"/api/v2/issues/{key}/events", "/api/v2/issues/{key}/artifacts", "/api/v2/asks",
		"/api/v2/projects/{key}/artifacts", "/api/v2/artifacts/{id}/versions/{number}":
		return true
	}
	return false
}
