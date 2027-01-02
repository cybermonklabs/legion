package tools

func dispatchHandoffWrite() Declaration {
	return Declaration{
		Tool: "dispatch_handoff_write",
		Commands: []Command{
			{
				Path:     []string{"handoff", "record"},
				Examples: []string{"dispatch handoff record --issue INFRA-3469 --phase implement --body '{\"summary\":\"The upload path is ready for review.\"}'"},
			},
		},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name: "create-handoff", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/handoffs", Document: Public, BodyMembers: []string{"actor", "phase", "body"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/handoffs", Document: Public, BodyMembers: []string{"actor", "phase", "body", "issue"}}},
				BuiltFrom: "resolve-issue",
			},
		},
		Right: RightNone,
	}
}
