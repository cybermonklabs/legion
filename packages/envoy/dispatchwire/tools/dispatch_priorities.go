package tools

func dispatchPriorities() Declaration {
	return Declaration{
		Tool:     "dispatch_priorities",
		Commands: []Command{{Path: []string{"priority", "list"}, Examples: []string{"dispatch priority list --project INFRA"}}},
		Steps: []Step{
			{Name: "list-priority", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/priorities", Document: Public, QueryKeys: []string{"project", "include", "limit", "offset"}}, Condition: "Once per page."},
			{Name: "list-agent-state", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/agents/states", Document: Public, QueryKeys: []string{"id"}}, Final: []Route{{Method: "GET", Path: "/api/v2/agents", Document: Public, QueryKeys: []string{"id"}}}, Condition: "When an issue under no priority or with parked priority work is claimed by a session, once per batch of sessions.", BuiltFrom: "list-priority"},
		},
		Right: RightNone,
	}
}
