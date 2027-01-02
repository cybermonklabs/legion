package tools

func dispatchSuggest() Declaration {
	return Declaration{
		Tool: "dispatch_suggest",
		Commands: []Command{
			{Path: []string{"comment", "suggest"}, Examples: []string{"dispatch comment suggest --artifact INFRA-3469/plan --quote 'all replicas' --replace-with 'each production replica'"}},
		},
		Steps: []Step{
			{
				Name:      "list-issue-by-reference",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the reference is an external repository reference, owner/repo#n",
			},
			{
				Name:      "read-issue",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public},
				Condition: "when the reference names an issue, its spec or its plan",
			},
			{
				Name:      "list-issue-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"slug", "include_deleted", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "slug", "include_deleted", "limit", "page_token"}}},
				Condition: "when the reference names an issue document by slug or name, first by slug, then with removed documents, then the whole list for the names of a refusal",
			},
			{
				Name:      "read-project-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v1/projects/{key}/artifacts/{slug}", Document: Unlisted},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "slug"}}},
				Condition: "when the reference names a project document",
			},
			{
				Name:      "list-project-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "reference", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "reference", "limit", "page_token"}}},
				Condition: "when the project document read does not identify the document, by reference and then the whole list for the names of a refusal",
			},
			{
				Name:      "read-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when the reference names a document by ID, the issue's spec or plan, or a removed issue document",
			},
			{
				Name:      "create-issue-comment",
				Role:      Main,
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/comments", Document: Public, BodyMembers: []string{"body", "anchor", "suggestion", "actor"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/comments", Document: Public, BodyMembers: []string{"body", "anchor", "suggestion", "actor", "issue"}}},
				Writes:    true,
				Condition: "when the suggestion is on a document of an issue",
				BuiltFrom: "read-issue",
			},
			{
				Name:      "create-document-comment",
				Role:      Main,
				Route:     Route{Method: "POST", Path: "/api/v2/artifacts/{id}/comments", Document: Public, BodyMembers: []string{"body", "anchor", "suggestion", "actor"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/comments", Document: Public, BodyMembers: []string{"body", "anchor", "suggestion", "actor", "document"}}},
				Writes:    true,
				Condition: "when the suggestion is on a project document",
				BuiltFrom: "read-project-artifact",
			},
		},
		Right: RightNone,
	}
}
