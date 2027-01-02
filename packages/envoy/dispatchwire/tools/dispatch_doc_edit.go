package tools

func dispatchDocEdit() Declaration {
	return Declaration{
		Tool: "dispatch_doc_edit",
		Commands: []Command{
			{
				Path:     []string{"artifact", "edit"},
				Operands: []Operand{{Name: "REF", Binding: "ref", Required: true}},
				Examples: []string{"dispatch artifact edit INFRA-3469/spec --ops-json '[{\"op\":\"replace\",\"find\":\"old text\",\"with\":\"new text\"}]'"},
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
				Name: "read-removed-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when the reference is a whole artifact id, or lookup finds a removed document and the command requires a live one",
			},
			{
				Name: "read-artifact-blocks", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"include"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"include"}}},
				Condition: "when an edit can remove an ask block",
			},
			{
				Name: "list-issue-ask", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/asks", Document: Public, QueryKeys: []string{"state", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"issue", "state", "limit", "page_token"}}},
				Condition: "when an issue document edit targets one or more ask blocks",
			},
			{
				Name: "list-artifact-ask", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}/asks", Document: Public, QueryKeys: []string{"state", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"document", "state", "limit", "page_token"}}},
				Condition: "when a project document edit targets one or more ask blocks",
			},
			{
				Name: "read-artifact-text", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"include"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"include"}}},
				Condition: "when no delete count was supplied",
			},
			{
				Name: "create-edit", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/artifacts/{id}/edits", Document: Public, BodyMembers: []string{"ops", "summary", "precondition", "delete_count", "actor"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/documents/{id}/edits", Document: Public, BodyMembers: []string{"ops", "summary", "precondition", "delete_count", "actor"}}},
				BuiltFrom: "read-artifact-text",
			},
			{
				Name: "related-ask", Role: Support, Writes: true,
				Route: Route{Method: "POST", Path: "/api/v2/projects/{key}/related-searches", Document: Public, QueryKeys: []string{"include"}, BodyMembers: []string{"text", "exclude_issue"}},
				Final: []Route{
					{Method: "POST", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"dry_run"}, BodyMembers: []string{"spec", "exclude_issue", "project"}},
					{Method: "POST", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"dry_run"}, BodyMembers: []string{"question", "exclude_issue", "project"}},
				},
				Condition: "once for each ask block whose meaning search timed out while applying the edit",
			},
		},
		Guards: []Guard{
			{Step: "create-edit", Description: "Refuse an edit that deletes or retypes an ask block whose question is still open, including when a deletion removes the block with its parent.", ServerTwin: "(*Service).refuseBatchDroppedAskBlocks (docs/dropped_asks.go)"},
		},
		Right: RightNone,
	}
}
