package tools

func dispatchReview() Declaration {
	return Declaration{
		Tool: "dispatch_review",
		Commands: []Command{
			{
				Path:     []string{"artifact", "review"},
				Operands: []Operand{{Name: "REF", Binding: "artifact", Required: true}},
				Examples: []string{"dispatch artifact review INFRA-3469/spec@v4 --verdict approved"},
			},
		},
		Going: Going{Excluded: "a review records an approval or a changes request in a person's name"},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name: "read-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public},
				Condition: "when the reference names an issue or an issue document",
			},
			{
				Name: "list-issue-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"include_deleted"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "include_deleted"}}},
				Condition: "when a named issue document is missing from the issue read, to look for removed documents",
			},
			{
				Name: "read-project-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "slug"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "slug"}}},
				Condition: "when the reference names a project document",
			},
			{
				Name: "list-project-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "reference", "include_deleted", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "reference", "include_deleted", "limit"}}},
				Condition: "when the first project lookup does not identify the document, including with removed documents if needed",
			},
			{
				Name: "read-removed-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when lookup finds a removed document and the command requires a live one",
			},
			{
				Name: "create-review", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/artifacts/{id}/reviews", Document: Public, BodyMembers: []string{"actor", "state", "reason", "version"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/answers", Document: Public, BodyMembers: []string{"actor", "state", "reason", "version", "document"}}},
				BuiltFrom: "read-issue",
			},
		},
		Right: RightApprove,
	}
}
