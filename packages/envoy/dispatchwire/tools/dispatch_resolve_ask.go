package tools

func dispatchResolveAsk() Declaration {
	return Declaration{
		Tool: "dispatch_resolve_ask",
		Commands: []Command{
			{Path: []string{"ask", "resolve"}, Operands: []Operand{{Name: "ID", Binding: "ask", Required: true}}, Examples: []string{"dispatch ask resolve ae74daa3-0d55-490a-9d5d-d54e660ab00a --kind resolved --reason 'The replica checks passed.'"}},
		},
		Policy: []string{"kind"},
		Steps: []Step{
			{
				Name:      "list-session-ask",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"state", "author_session"}},
				Condition: "when a short ID must be resolved against this session\u2019s open asks or when an invalid ID needs a list of choices",
			},
			{
				Name:      "read-ask",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/asks/{id}", Document: Public},
				Condition: "when the ID is a reference and its owner must be checked",
			},
			{
				Name:      "read-issue",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"include"}},
				Condition: "when a document reference on an issue must be checked against the ask",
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
				Name:      "list-issue-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"include_deleted"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "include_deleted"}}},
				Condition: "when a named issue document is missing from the issue response",
			},
			{
				Name:   "set-state",
				Role:   Main,
				Route:  Route{Method: "PUT", Path: "/api/v2/asks/{id}/state", Document: Public, BodyMembers: []string{"state", "reason", "actor"}},
				Final:  []Route{{Method: "PATCH", Path: "/api/v2/asks/{id}", Document: Public, BodyMembers: []string{"state", "reason", "actor"}}},
				Writes: true,
			},
			{
				Name:      "read-ask-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when the returned ask belongs to a project document",
			},
		},
		Guards: []Guard{
			{Step: "set-state", Description: "Refuse an ask reference that names a different owner from the stored ask.", Notice: "the caller's key skipped the client check that the ask reference names the stored ask's owner; the server does not repeat it"},
		},
		Right: RightNone,
	}
}
