package tools

func dispatchDeliveryRank() Declaration {
	return Declaration{
		Tool:     "dispatch_delivery_rank",
		Commands: []Command{{Path: []string{"issue", "list"}, Targets: []string{"--key"}, Examples: []string{"dispatch issue list --sort delivery_rank --key INFRA-3469"}}},
		Steps: []Step{
			{Writes: true, Keyless: true, Name: "rank-issue", Role: Main, Route: Route{Method: "POST", Path: "/api/v2/delivery-rank", Document: Public, BodyMembers: []string{"issues"}}, Final: []Route{{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"key", "sort", "limit"}}}, Condition: "When ranking explicitly named issues across projects."},
			{Writes: true, Keyless: true, Name: "rank-project-work", Role: Main, Route: Route{Method: "POST", Path: "/api/v2/projects/{key}/delivery-rank", Document: Public, BodyMembers: []string{"returned", "starting", "holding", "waiting"}}, Final: []Route{{Method: "GET", Path: "/api/internal/projects/{key}/work", Document: Internal}}, Condition: "When today's command receives --project to compute a daemon admission decision."},
		},
		Right: RightNone,
	}
}
