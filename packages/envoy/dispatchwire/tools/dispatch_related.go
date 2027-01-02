package tools

func dispatchRelated() Declaration {
	return Declaration{
		Tool:     "dispatch_related",
		Commands: []Command{{Path: []string{"related"}, Examples: []string{"dispatch related --project INFRA --title 'Dispatch route declarations'"}}},
		Steps: []Step{{
			Writes: true,
			Name:   "search-related", Role: Main,
			Route: Route{Method: "POST", Path: "/api/v2/projects/{key}/related-searches", Document: Public, QueryKeys: []string{"include"}, BodyMembers: []string{"title", "text", "exclude_issues", "keywords_only"}},
			Final: []Route{
				{Method: "POST", Path: "/api/v2/issues", Document: Public, BodyMembers: []string{"project", "title", "spec", "dry_run"}},
				{Method: "POST", Path: "/api/v2/asks", Document: Public, BodyMembers: []string{"project", "question", "dry_run"}},
			},
		}},
		Right: RightNone,
	}
}
