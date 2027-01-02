package tools

func dispatchSuggest() Declaration {
	return Declaration{
		Tool: "dispatch_suggest",
		Commands: []Command{
			{Path: []string{"comment", "suggest"}, Examples: []string{"dispatch comment suggest --issue INFRA-3469 --artifact plan --quote 'all replicas' --replace-with 'each production replica'"}},
		},
		Steps: []Step{
			{
				Name:      "list-issue-by-reference",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name:      "read-issue",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"include"}},
				Condition: "when the suggested change is on an issue document",
			},
			{
				Name:      "list-issue-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"include_deleted"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "include_deleted"}}},
				Condition: "when a named issue document is missing from the issue response",
			},
			{
				Name:      "list-project-artifact-by-slug",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "slug"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "slug"}}},
				Condition: "when a project document is named, to look it up by slug before searching by reference",
			},
			{
				Name:      "list-project-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "reference", "include_deleted", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "reference", "include_deleted", "limit", "page_token"}}},
				Condition: "when the project document lookup needs the artifact list, including retired candidates or the names for a refusal",
			},
			{
				Name:      "read-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when the document lookup needs to read a retired document by ID",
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
				BuiltFrom: "list-project-artifact-by-slug",
			},
		},
		Right: RightNone,
	}
}
