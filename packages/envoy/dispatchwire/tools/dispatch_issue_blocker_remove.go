package tools

func dispatchIssueBlockerRemove() Declaration {
	return Declaration{
		Tool:     "dispatch_issue_blocker_remove",
		Commands: []Command{{Path: []string{"issue", "update"}, Operands: []Operand{{Name: "KEY", Binding: "issue", Required: true}}, Targets: []string{"--remove-needs"}, Examples: []string{"dispatch issue update INFRA-3469 --remove-needs INFRA-6699"}}},
		Going:    Going{Excluded: "dispatch_issue_blocker_remove would send its list the same way, so the catalogue has no action that changes an issue's blocked-by links"},
		Steps: []Step{
			{Name: "resolve-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}}, Condition: "When the issue is named by an external reference."},
			{Name: "update-issue", Role: Main, Route: Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"needs_remove", "actor"}}, Writes: true},
		},
		Right: RightNone,
	}
}
