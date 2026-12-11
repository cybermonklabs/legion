package api

// RoutePatterns returns the patterns registered by the API, including its catch-all.
func RoutePatterns() []string {
	routes := (&server{}).routes()
	patterns := make([]string, 0, len(routes))
	for _, route := range routes {
		patterns = append(patterns, route.pattern)
	}
	return patterns
}
