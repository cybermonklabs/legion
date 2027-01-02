package tools

func dispatchArtifactRename() Declaration {
	return Declaration{
		Tool: "dispatch_artifact_rename",
		Commands: []Command{
			{
				Path:     []string{"artifact", "update"},
				Operands: []Operand{{Name: "REF", Binding: "artifact", Required: true}},
				Examples: []string{"dispatch artifact update INFRA-3469/artifact/notes-md --name 'Rollout notes.md'"},
			},
		},
		Going: Going{Excluded: "dispatch_artifact_rename renames a document"},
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
				Condition: "when the reference is a whole artifact id, or lookup finds a removed document and the command requires a live one",
			},
			{
				Name: "update-artifact", Role: Main, Writes: true,
				Route:     Route{Method: "PATCH", Path: "/api/v2/artifacts/{id}", Document: Public, BodyMembers: []string{"name", "actor"}},
				Final:     []Route{{Method: "PATCH", Path: "/api/v2/documents/{id}", Document: Public, BodyMembers: []string{"name", "actor"}}},
				BuiltFrom: "read-issue",
			},
		},
		Right: RightNone,
	}
}
