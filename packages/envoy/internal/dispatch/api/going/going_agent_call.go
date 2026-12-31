package going

func GoingAgentReadRoute(pattern string) bool {
	switch pattern {
	case "/api/v1/whoami", "/api/v1/limits", "/api/v2/priorities", "/api/v1/agents",
		"/api/v2/issues", "/api/v2/issues/{key}", "/api/v2/projects/{key}/issues",
		"/api/v2/projects/{key}/architecture",
		"/api/v1/people", "/api/v2/projects", "/api/v2/projects/{key}/labels",
		"/api/v2/issues/{key}/comments", "/api/v2/artifacts/{id}", "/api/v2/search-results":
		return true
	}
	return false
}
