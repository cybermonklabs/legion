package tools

func dispatchArtifactDelete() Declaration {
	return Declaration{
		Tool: "dispatch_artifact_delete",
		Commands: []Command{
			{
				Path:     []string{"artifact", "delete"},
				Operands: []Operand{{Name: "REF", Binding: "artifact", Required: true}},
				Examples: []string{"dispatch artifact delete INFRA-3469/artifact/empty-notes-md"},
			},
		},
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
				Route:     Route{Method: "GET", Path: "/api/v1/projects/{key}/artifacts/{slug}", Document: Unlisted},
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
				Name: "read-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when the reference names a document by its ID or names an issue's spec",
			},
			{
				Name: "delete-artifact", Role: Main, Writes: true, Recipients: true,
				Route:     Route{Method: "DELETE", Path: "/api/v2/artifacts/{id}", Document: Public, BodyMembers: []string{"actor"}},
				Final:     []Route{{Method: "DELETE", Path: "/api/v2/documents/{id}", Document: Public, BodyMembers: []string{"actor"}}},
				BuiltFrom: "read-issue",
			},
		},
		Right: RightPerson,
	}
}
