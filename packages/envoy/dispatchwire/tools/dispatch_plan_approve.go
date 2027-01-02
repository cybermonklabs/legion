package tools

func dispatchPlanApprove() Declaration {
	return Declaration{
		Tool: "dispatch_plan_approve",
		Commands: []Command{
			{
				Path:     []string{"artifact", "approve"},
				Operands: []Operand{{Name: "REF", Binding: "artifact", Required: true}},
				Examples: []string{"dispatch artifact approve INFRA-3469/plan@v4"},
			},
		},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name: "read-plan-owner", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}},
				Condition: "when no plan document was given and the command looks up the issue\u2019s plan role",
			},
			{
				Name: "read-issue", Role: Support,
				Route: Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public},
			},
			{
				Name: "list-issue-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"include_deleted"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "include_deleted"}}},
				Condition: "when a named issue document is missing from the issue read, to look for removed documents",
			},
			{
				Name: "read-removed-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when lookup finds a removed document and the command requires a live one",
			},
			{
				Name: "approve-plan-review", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/artifacts/{id}/plan-reviews", Document: Public, BodyMembers: []string{"actor", "version"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/answers", Document: Public, BodyMembers: []string{"actor", "document", "version", "kind"}}},
				BuiltFrom: "read-issue",
			},
		},
		Right: RightNone,
	}
}
