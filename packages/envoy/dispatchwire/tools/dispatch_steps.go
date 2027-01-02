package tools

func dispatchSteps() Declaration {
	return Declaration{
		Tool:     "dispatch_steps",
		Commands: []Command{{Path: []string{"step", "list"}, Examples: []string{"dispatch step list --issue DSP-42"}}},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "When the issue is named by an external reference.",
			},
			{
				Name: "list-step-task", Role: Main, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/step-tasks", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/issues/{key}/runs", Document: Public, QueryKeys: []string{"limit", "page_token"}}},
				Condition: "Once for each page of tasks and their runs.",
			},
		},
		Right: RightNone,
	}
}
