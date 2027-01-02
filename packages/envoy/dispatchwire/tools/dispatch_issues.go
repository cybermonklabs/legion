package tools

func dispatchIssues() Declaration {
	return Declaration{
		Tool:     "dispatch_issues",
		Commands: []Command{{Path: []string{"issue", "list"}, Examples: []string{"dispatch issue list --project INFRA --status todo"}}},
		Steps: []Step{
			{Name: "list-issue", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"project", "status", "parent", "label", "priority", "updated_from", "route_status", "sort", "limit", "offset"}}},
			{Name: "list-agent-state", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/agents/states", Document: Public, QueryKeys: []string{"id"}}, Final: []Route{{Method: "GET", Path: "/api/v2/agents", Document: Public, QueryKeys: []string{"id"}}}, Condition: "When printing text and an issue is claimed by a session, once per batch of sessions.", BuiltFrom: "list-issue"},
		},
		Right: RightNone,
	}
}
