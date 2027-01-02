package tools

func dispatchOpenAsks() Declaration {
	return Declaration{
		Tool:     "dispatch_open_asks",
		Commands: []Command{{Path: []string{"ask", "list"}, Examples: []string{"dispatch ask list", "dispatch ask list --project DSP"}}},
		Steps: []Step{
			{
				Name: "list-open-ask", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"state", "author_session", "project", "limit", "offset"}},
				Condition: "Once for each page when --as-of is absent. Filter by --project when given and by the session otherwise.",
			},
			{
				Name: "list-historical-open-ask", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v1/asks/open", Document: Unlisted, QueryKeys: []string{"author_session", "project", "as_of"}},
				Condition: "When --as-of is given. Filter by --project when given and by the session otherwise.",
			},
		},
		Right: RightNone,
	}
}
