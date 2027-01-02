package tools

func dispatchResults() Declaration {
	return Declaration{
		Tool: "dispatch_results",
		Commands: []Command{{
			Path:     []string{"result", "list"},
			Examples: []string{"dispatch result list --issue DSP-42", "dispatch result list --project DSP --commit 1111111111111111111111111111111111111111"},
		}},
		Steps: []Step{
			{
				Name: "list-project-result", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/spec-check-results", Document: Public, QueryKeys: []string{"commit", "check", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/results", Document: Public, QueryKeys: []string{"project", "commit", "check", "limit", "page_token"}}},
				Condition: "For each page of results when --project is given.",
			},
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref", "as_of"}},
				Condition: "When --issue names an external reference.",
			},
			{
				Name: "list-issue-check", Role: Main, BuiltFrom: "resolve-issue",
				Route: Route{Method: "GET", Path: "/api/v2/issues/{key}/checks", Document: Public, QueryKeys: []string{"at", "limit", "offset"}},
				Final: []Route{
					{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"include"}},
					{Method: "GET", Path: "/api/v2/results", Document: Public, QueryKeys: []string{"issue", "at", "limit", "page_token"}},
				},
				Condition: "For each page of checks when --issue is given without --as-of.",
			},
			{
				Name: "list-historical-issue-result", Role: Main, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "GET", Path: "/api/v1/issues/{key}/results", Document: Unlisted, QueryKeys: []string{"as_of"}},
				Condition: "When --issue and --as-of are given.",
			},
			{
				Name: "read-check-owner-issue", Role: Support, BuiltFrom: "list-issue-check",
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}},
				Condition: "Once for each distinct owner of a check whose verdict names no program or deployment, when printing text.",
			},
		},
		Right: RightNone,
	}
}
