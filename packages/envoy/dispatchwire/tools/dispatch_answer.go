package tools

func dispatchAnswer() Declaration {
	return Declaration{
		Tool: "dispatch_answer",
		Commands: []Command{
			{Path: []string{"ask", "answer"}, Operands: []Operand{{Name: "ID", Binding: "ask", Required: true}}, Examples: []string{"dispatch ask answer ae74daa3-0d55-490a-9d5d-d54e660ab00a --edited-at null --text 'Use the earlier release window.'"}},
		},
		Going: Going{Excluded: "an answer records a person's answer to an ask in their name"},
		Steps: []Step{
			{
				Name:  "read-ask",
				Role:  Support,
				Route: Route{Method: "GET", Path: "/api/v2/asks/{id}", Document: Public},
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
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}},
				Condition: "when the ask belongs to a project document",
			},
			{
				Name:   "answer-ask",
				Role:   Main,
				Route:  Route{Method: "PUT", Path: "/api/v2/asks/{id}/state", Document: Public, BodyMembers: []string{"state", "selected", "text", "expected_edited_at", "actor"}},
				Final:  []Route{{Method: "POST", Path: "/api/v2/answers", Document: Public, BodyMembers: []string{"ask", "selected", "text", "expected_edited_at", "actor"}}},
				Writes: true,
			},
		},
		Guards: []Guard{
			{Step: "answer-ask", Description: "Refuse an ask reference that names a different owner from the stored ask.", Notice: "the caller's key skipped the client check that the ask reference names the stored ask's owner; the server does not repeat it"},
			{Step: "answer-ask", Description: "Refuse an approval request; its answer is a review of the document version.", Notice: "the caller's key skipped the client check that the ask is a question; the server does not repeat it"},
		},
		Right: RightApprove,
	}
}
