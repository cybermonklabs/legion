package tools

func dispatchPlans() Declaration {
	return Declaration{
		Tool:     "dispatch_plans",
		Commands: []Command{{Path: []string{"issue", "list"}, Targets: []string{"--plans"}, Examples: []string{"dispatch issue list --project INFRA --status done --plans"}}},
		Steps:    []Step{{Name: "list-plan", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/plans", Document: Public, QueryKeys: []string{"from", "to", "planned_or_rated", "limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"project", "status", "closed_from", "closed_to", "sort", "include", "limit", "continuation"}}}, Condition: "Once per page with --closed-since. Without it, requests the first page of issues with a plan or rating and the total across all finished issues."}},
		Right:    RightNone,
	}
}
