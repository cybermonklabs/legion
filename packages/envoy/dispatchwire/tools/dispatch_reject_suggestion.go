package tools

func dispatchRejectSuggestion() Declaration {
	return Declaration{
		Tool: "dispatch_reject_suggestion",
		Commands: []Command{
			{Path: []string{"comment", "reject"}, Operands: []Operand{{Name: "ID", Binding: "comment", Required: true}}, Examples: []string{"dispatch comment reject cf893806-5b3c-4e3a-98d2-2c78443dd280"}},
		},
		Going: Going{Excluded: "dispatch_reject_suggestion rejects a suggestion"},
		Steps: []Step{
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
				Name:      "read-reference-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when a project document reference names a retired document that must be read by ID",
			},
			{
				Name:      "list-issue-comment",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/comments", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/comments", Document: Public, QueryKeys: []string{"issue", "limit", "page_token"}}},
				Condition: "when a short ID occurs in a comment reference on an issue",
			},
			{
				Name:      "list-document-comment",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}/comments", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/comments", Document: Public, QueryKeys: []string{"document", "limit", "page_token"}}},
				Condition: "when a short ID occurs in a comment reference on a project document",
			},
			{
				Name:      "read-comment",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/comments/{id}", Document: Public},
				Condition: "when the ID is a reference and its owner must be checked",
			},
			{
				Name:      "read-issue",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}},
				Condition: "when a referenced comment was missing and the issue must be checked for the refusal",
			},
			{
				Name:   "set-state",
				Role:   Main,
				Route:  Route{Method: "PUT", Path: "/api/v2/comments/{id}/state", Document: Public, BodyMembers: []string{"state", "actor"}},
				Final:  []Route{{Method: "PATCH", Path: "/api/v2/comments/{id}", Document: Public, BodyMembers: []string{"suggestion_state", "actor"}}},
				Writes: true,
			},
			{
				Name:      "read-comment-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "after the write when the returned comment belongs to a project document that was not resolved earlier",
			},
		},
		Guards: []Guard{
			{Step: "set-state", Description: "Refuse a comment reference that names a different owner from the stored item.", Notice: "the caller's key skipped the client check that the comment reference names the stored item's owner; the server does not repeat it"},
		},
		Right: RightNone,
	}
}
