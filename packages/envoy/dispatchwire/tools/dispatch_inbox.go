package tools

func dispatchInbox() Declaration {
	return Declaration{
		Tool:     "dispatch_inbox",
		Commands: []Command{{Path: []string{"inbox", "view"}, Examples: []string{"dispatch inbox view"}}},
		Steps: []Step{
			{Name: "read-identity", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/me", Document: Public}},
			{
				Name: "list-credential-request", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/credential-requests", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/me/credential-requests", Document: Public, QueryKeys: []string{"limit", "page_token"}}},
				Condition: "Once for each page of credential requests when --as-of is absent. The read starts before the inbox request and can run alongside it.",
			},
			{Name: "read-inbox", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/me/inbox", Document: Public, QueryKeys: []string{"state", "as_of"}}},
		},
		Right: RightPerson,
	}
}
