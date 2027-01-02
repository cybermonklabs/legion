package tools

func dispatchDeploy() Declaration {
	return Declaration{
		Tool:     "dispatch_deploy",
		Commands: []Command{{Path: []string{"deploy", "record"}, Examples: []string{"dispatch deploy record --repo acme/widgets --program worker --commit 1111111111111111111111111111111111111111"}}},
		Steps: []Step{{
			Name: "create-deploy", Role: Main, Writes: true,
			Route: Route{Method: "POST", Path: "/api/v2/deploys", Document: Public, BodyMembers: []string{"repo", "program", "commit", "deployed_at", "url"}},
		}},
		Right: RightNone,
	}
}
