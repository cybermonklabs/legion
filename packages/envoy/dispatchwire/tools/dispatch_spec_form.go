package tools

func dispatchSpecForm() Declaration {
	return Declaration{
		Tool: "dispatch_spec_form",
		Commands: []Command{
			{
				Path:     []string{"artifact", "check"},
				Operands: []Operand{{Name: "REF", Binding: "ref", Required: false}},
				Examples: []string{"dispatch artifact check INFRA-3469/spec@v4"},
			},
		},
		Steps: []Step{
			{
				Name: "read-caller", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/me", Document: Public},
				Condition: "when the reference is an HTTP URL that matches none of the configured Dispatch origins",
			},
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name: "read-root-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}},
				Condition: "when --root names the root of a report",
			},
			{
				Name: "list-child-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"parent", "limit", "offset"}},
				Condition: "once for each page of children of each parent in the subtree when --root is given",
			},
			{
				Name: "list-child-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "limit"}}},
				Condition: "once for each page of documents of each descendant issue when --root is given",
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
				Name: "read-spec-form", Role: Main,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}/spec-form", Document: Public, QueryKeys: []string{"version"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"version", "include"}}},
				Condition: "for the named document, or once for each eligible spec and Verification document when an issue or root is given",
			},
		},
		Right: RightNone,
	}
}
