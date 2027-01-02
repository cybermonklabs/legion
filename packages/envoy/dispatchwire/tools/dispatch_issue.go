package tools

func dispatchIssue() Declaration {
	return Declaration{
		Tool:     "dispatch_issue",
		Commands: []Command{{Path: []string{"issue", "create"}, Examples: []string{"dispatch issue create --project INFRA --title 'Describe the Dispatch routes'"}}},
		Policy:   []string{"priority", "parent"},
		Steps: []Step{
			{Name: "create-issue", Role: Main, Route: Route{Method: "POST", Path: "/api/v2/issues", Document: Public, BodyMembers: []string{"project", "title", "parent", "needs", "blocked_by", "advances", "external", "force", "spec", "priority", "assignee", "components", "repo", "due_date", "labels", "actor"}}, Writes: true},
			{Writes: true, Name: "search-related", Role: Support, Route: Route{Method: "POST", Path: "/api/v2/projects/{key}/related-searches", Document: Public, QueryKeys: []string{"include"}, BodyMembers: []string{"title", "text", "exclude_issue"}}, Final: []Route{{Method: "POST", Path: "/api/v2/issues", Document: Public, BodyMembers: []string{"project", "title", "spec", "dry_run"}}, {Method: "POST", Path: "/api/v2/asks", Document: Public, BodyMembers: []string{"project", "question", "dry_run"}}}, Condition: "When the issue response says the comparison by meaning timed out, run the related search as a dry run."},
			{Name: "list-architecture-source", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/architecture-sources", Document: Public, QueryKeys: []string{"limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/projects/{key}", Document: Public, QueryKeys: []string{"include"}}}, Condition: "When the created issue has no resolved components and did not opt out of architecture, once per page."},
		},
		Right: RightNone,
	}
}
