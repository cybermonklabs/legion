package tools

func dispatchEditAsk() Declaration {
	return Declaration{
		Tool: "dispatch_edit_ask",
		Commands: []Command{
			{Path: []string{"ask", "update"}, Operands: []Operand{{Name: "ID", Binding: "ask", Required: true}}, Examples: []string{"dispatch ask update ae74daa3-0d55-490a-9d5d-d54e660ab00a --question 'Which replica lacks a passing check?'"}},
		},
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
				Condition: "when the ID is a reference, to verify its owner, or when --delete-count is omitted, to locate any document block",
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
				Name:      "read-ask-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"include"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"include"}}},
				Condition: "when a retired target must be read by ID or the ask sits in a document block and --delete-count is omitted",
			},
			{
				Name:      "update-ask",
				Role:      Main,
				Route:     Route{Method: "PATCH", Path: "/api/v2/asks/{id}", Document: Public, BodyMembers: []string{"question", "options", "multiple", "urgency", "delete_count", "actor"}},
				Writes:    true,
				BuiltFrom: "read-ask-artifact",
			},
			{
				Name:      "read-edited-ask-artifact",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "after the edit when the returned ask belongs to a project document",
			},
		},
		Guards: []Guard{
			{Step: "update-ask", Description: "Refuse an ask reference that names a different owner from the stored ask.", Notice: "the caller's key skipped the client check that the ask reference names the stored ask's owner; the server does not repeat it"},
		},
		Right: RightNone,
	}
}
