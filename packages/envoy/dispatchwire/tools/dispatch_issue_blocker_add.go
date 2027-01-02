package tools

func dispatchIssueBlockerAdd() Declaration {
	return Declaration{
		Tool:     "dispatch_issue_blocker_add",
		Commands: []Command{{Path: []string{"issue", "update"}, Operands: []Operand{{Name: "KEY", Binding: "issue", Required: true}}, Targets: []string{"--needs"}, Examples: []string{"dispatch issue update INFRA-3469 --needs INFRA-6699"}}},
		Going:    Going{Excluded: "dispatch_issue_blocker_add would send its blocked_by list as the body member of that name, since the catalogue's caller sends each argument as the member of its own name (GoingCaller.Do), and that member replaces the issue's whole list of blocked-by links"},
		Steps: []Step{
			{Name: "resolve-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}}, Condition: "When the issue is named by an external reference."},
			{Name: "update-issue", Role: Main, Route: Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"needs_add", "actor"}}, Writes: true},
		},
		Right: RightNone,
	}
}
