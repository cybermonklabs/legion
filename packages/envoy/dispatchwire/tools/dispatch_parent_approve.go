package tools

func dispatchParentApprove() Declaration {
	return Declaration{
		Tool: "dispatch_parent_approve",
		Commands: []Command{
			{
				Path:     []string{"artifact", "approve"},
				Operands: []Operand{{Name: "REF", Binding: "spec_version", Required: true}, {Name: "VERIFICATION_REF", Binding: "verification_version", Required: false}},
				Targets:  []string{"--divides", "--carries"},
				Examples: []string{"dispatch artifact approve INFRA-3470/spec@v2 INFRA-3470/artifact/verification-md@v3 --divides '{\"checkpoint\":\"dispatch://INFRA-3469/spec#b-checkpoint\"}' --carries '{\"smoke\":\"dispatch://INFRA-3469/artifact/verification-md#b-smoke\"}'"},
			},
		},
		Going: Going{Excluded: "a parent approval records the parent architect's own decision"},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name: "approve-child-design", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/parent-approvals", Document: Public, BodyMembers: []string{"spec_version", "verification_version", "divides", "carries"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/answers", Document: Public, BodyMembers: []string{"issue", "spec_version", "verification_version", "divides", "carries", "kind"}}},
				BuiltFrom: "resolve-issue",
			},
		},
		Right: RightNone,
	}
}
