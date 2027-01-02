package tools

func dispatchDeploys() Declaration {
	return Declaration{
		Tool:     "dispatch_deploys",
		Commands: []Command{{Path: []string{"deploy", "list"}, Examples: []string{"dispatch deploy list --repo acme/widgets"}}},
		Steps: []Step{{
			Name: "list-deploy", Role: Main,
			Route:     Route{Method: "GET", Path: "/api/v2/deploys", Document: Public, QueryKeys: []string{"repo", "limit", "offset"}},
			Condition: "Once for each page of deployments.",
		}},
		Right: RightNone,
	}
}
