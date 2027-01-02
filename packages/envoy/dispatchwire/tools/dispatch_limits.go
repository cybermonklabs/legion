package tools

func dispatchLimits() Declaration {
	return Declaration{
		Tool:     "dispatch_limits",
		Commands: []Command{{Path: []string{"limit", "list"}, Examples: []string{"dispatch limit list"}}},
		Steps:    []Step{{Name: "read-schema", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/schema", Document: Public}}},
		Right:    RightNone,
	}
}
