package tools

func dispatchProject() Declaration {
	return Declaration{
		Tool:     "dispatch_project",
		Commands: []Command{{Path: []string{"project", "create"}, Examples: []string{"dispatch project create --key DOC --name 'Documentation'"}}},
		Policy:   []string{"default_assignee"},
		Steps:    []Step{{Name: "create-project", Role: Main, Route: Route{Method: "POST", Path: "/api/v2/projects", Document: Public, BodyMembers: []string{"key", "name", "default_assignee", "actor"}}, Writes: true}},
		Right:    RightNone,
	}
}
