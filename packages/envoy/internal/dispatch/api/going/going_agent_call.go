package going

func GoingAgentReadRoute(pattern string) bool {
	switch pattern {
	case "/api/v2/me", "/api/v2/limit-set", "/api/v2/priorities", "/api/v2/agents",
		"/api/v2/issues", "/api/v2/issues/{key}", "/api/v2/projects/{key}/issues",
		"/api/v2/projects/{key}/architecture",
		"/api/v2/users", "/api/v2/projects", "/api/v2/projects/{key}/labels",
		"/api/v2/issues/{key}/comments", "/api/v2/artifacts/{id}", "/api/v2/search-results":
		return true
	}
	return false
}
