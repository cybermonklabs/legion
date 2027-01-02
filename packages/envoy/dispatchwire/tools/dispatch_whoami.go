package tools

func dispatchWhoami() Declaration {
	return Declaration{
		Tool:     "dispatch_whoami",
		Commands: []Command{{Path: []string{"auth", "view"}, Examples: []string{"dispatch auth view"}}},
		Steps:    []Step{{Name: "read-identity", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/me", Document: Public}}},
		Right:    RightNone,
	}
}
