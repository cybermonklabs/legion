package tools

func dispatchProjects() Declaration {
	return Declaration{
		Tool:     "dispatch_projects",
		Commands: []Command{{Path: []string{"project", "list"}, Examples: []string{"dispatch project list"}}},
		Steps:    []Step{{Name: "list-project", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/projects", Document: Public, QueryKeys: []string{"limit", "offset"}}, Condition: "Once per page."}},
		Right:    RightNone,
	}
}
