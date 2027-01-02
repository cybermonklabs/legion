package tools

func dispatchNextIssue() Declaration {
	return Declaration{
		Tool:     "dispatch_next_issue",
		Commands: []Command{{Path: []string{"issue", "list"}, Targets: []string{"--ready"}, Examples: []string{"dispatch issue list --project INFRA --ready"}}},
		Steps: []Step{
			{Name: "list-issue", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/issues", Document: Public, QueryKeys: []string{"status", "limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"project", "status", "limit", "continuation"}}}, Condition: "Once per page of Todo issues."},
			{Name: "list-open-ask", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"project", "state"}}, Condition: "When filtering Todo issues for open asks."},
			{Writes: true, Keyless: true, Name: "rank-issue", Role: Main, Route: Route{Method: "POST", Path: "/api/v2/delivery-rank", Document: Public, BodyMembers: []string{"issues"}}, Final: []Route{{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"key", "sort", "limit"}}}, Condition: "When at least one Todo issue is eligible and has no open asks.", BuiltFrom: "list-issue"},
		},
		Right: RightNone,
	}
}
