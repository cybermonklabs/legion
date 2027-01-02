package tools

func dispatchFollow() Declaration {
	return Declaration{
		Tool: "dispatch_follow",
		Commands: []Command{
			{Path: []string{"ask", "follow"}, Operands: []Operand{{Name: "ID", Binding: "ask", Required: true}}, Examples: []string{"dispatch ask follow 01942af2-2000-7000-8000-000000000042"}},
			{Path: []string{"comment", "follow"}, Operands: []Operand{{Name: "ID", Binding: "comment", Required: true}}, Examples: []string{"dispatch comment follow 01942af2-2000-7000-8000-000000000043"}},
		},
		Steps: []Step{
			{Name: "list-session-ask", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"state", "author_session"}}, Condition: "When resolving an ask ID prefix or listing open asks for an invalid ID."},
			{Name: "read-ask", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/asks/{id}", Document: Public}, BuiltFrom: "list-session-ask", Condition: "Before following an ask, to check the owner in a reference and to describe what the session followed."},
			{Name: "read-ask-owner-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"include"}}, Condition: "When verifying the issue document named in an ask reference."},
			{Name: "list-issue-artifact", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"include_deleted"}}, Final: []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "include_deleted"}}}, Condition: "When the issue read does not include the document named in the ask reference."},
			{Name: "list-project-artifact-by-slug", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "slug"}}, Final: []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "slug"}}}, Condition: "When looking up the document named by an ask or comment reference by slug."},
			{Name: "list-project-artifact", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "reference", "include_deleted", "limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "reference", "include_deleted", "limit", "page_token"}}}, Condition: "When searching a project's documents to resolve a reference or to explain a missing document."},
			{Name: "read-reference-artifact", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public}, Final: []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}}, Condition: "When a document reference names a retired project document that must be read by ID."},
			{Name: "set-ask-follower", Role: Main, Writes: true, BuiltFrom: "list-session-ask", Route: Route{Method: "PUT", Path: "/api/v2/asks/{id}/followers/{session_id}", Document: Public, BodyMembers: []string{"actor"}}, Final: []Route{{Method: "PUT", Path: "/api/v2/follows/{follower}/{node}", Document: Public, BodyMembers: []string{"actor", "state"}}}, Condition: "When the command is ask follow."},
			{Name: "read-followed-ask-artifact", Role: Support, BuiltFrom: "read-ask", Route: Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public}, Final: []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}}, Condition: "After following an ask on a project document, to name the document in the result."},
			{Name: "list-issue-comment", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}/comments", Document: Public, QueryKeys: []string{"limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/comments", Document: Public, QueryKeys: []string{"issue", "limit", "page_token"}}}, Condition: "When resolving a short comment ID in a reference on an issue."},
			{Name: "list-document-comment", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/artifacts/{id}/comments", Document: Public, QueryKeys: []string{"limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/comments", Document: Public, QueryKeys: []string{"document", "limit", "page_token"}}}, Condition: "When resolving a short comment ID in a reference on a project document."},
			{Name: "read-comment", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/comments/{id}", Document: Public}, Condition: "When the comment is named by a reference or by a non-UUID ID."},
			{Name: "read-missing-comment-owner", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}}, Condition: "When a referenced comment is missing and its named issue must be checked for the refusal."},
			{Name: "set-comment-follower", Role: Main, Writes: true, Recipients: true, BuiltFrom: "read-comment", Route: Route{Method: "PUT", Path: "/api/v2/comments/{id}/followers/{session_id}", Document: Public, BodyMembers: []string{"actor"}}, Final: []Route{{Method: "PUT", Path: "/api/v2/follows/{follower}/{node}", Document: Public, BodyMembers: []string{"actor", "state"}}}, Condition: "When the command is comment follow."},
		},
		Guards: []Guard{
			{Step: "set-ask-follower", Description: "Refuse an ask reference that names a different owner from the stored ask.", Notice: "the caller's key skipped the client check that the ask reference names the stored ask's owner; the server does not repeat it"},
			{Step: "set-comment-follower", Description: "Refuse a comment reference that names a different owner from the stored comment.", Notice: "the caller's key skipped the client check that the comment reference names the stored comment's owner; the server does not repeat it"},
		},
		Right: RightNone,
	}
}
