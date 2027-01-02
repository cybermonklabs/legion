package tools

func dispatchFollowers() Declaration {
	return Declaration{
		Tool: "dispatch_followers",
		Commands: []Command{{
			Path:     []string{"follower", "list"},
			Examples: []string{"dispatch follower list --comment 01942af2-2000-7000-8000-000000000043", "dispatch follower list --issue DSP-42"},
		}},
		Steps: []Step{
			{Name: "resolve-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}}, Condition: "When --issue names an external reference."},
			{Name: "list-issue-subscriber", Role: Main, BuiltFrom: "resolve-issue", Route: Route{Method: "GET", Path: "/api/v2/issues/{key}/subscribers", Document: Public, QueryKeys: []string{"limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/follows", Document: Public, QueryKeys: []string{"node", "limit", "page_token"}}}, Condition: "Once for each page when listing subscribers of an issue."},
			{Name: "list-project-artifact-by-slug", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "slug"}}, Final: []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "slug"}}}, Condition: "When looking up the project document named by a comment reference by slug."},
			{Name: "list-project-artifact", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "reference", "include_deleted", "limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "reference", "include_deleted", "limit", "page_token"}}}, Condition: "When searching a project's documents to resolve a reference or to explain a missing document."},
			{Name: "read-reference-artifact", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public}, Final: []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public}}, Condition: "When a comment reference names a retired project document that must be read by ID."},
			{Name: "list-issue-comment", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}/comments", Document: Public, QueryKeys: []string{"limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/comments", Document: Public, QueryKeys: []string{"issue", "limit", "page_token"}}}, Condition: "When resolving a short comment ID in a reference on an issue."},
			{Name: "list-document-comment", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/artifacts/{id}/comments", Document: Public, QueryKeys: []string{"limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/comments", Document: Public, QueryKeys: []string{"document", "limit", "page_token"}}}, Condition: "When resolving a short comment ID in a reference on a project document."},
			{Name: "read-comment", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/comments/{id}", Document: Public}, Condition: "When the comment is named by a reference or by a non-UUID ID."},
			{Name: "read-missing-comment-owner", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}}, Condition: "When a referenced comment is missing and its named issue must be checked for the refusal."},
			{Name: "list-comment-follower", Role: Main, BuiltFrom: "read-comment", Route: Route{Method: "GET", Path: "/api/v2/comments/{id}/followers", Document: Public}, Final: []Route{{Method: "GET", Path: "/api/v2/follows", Document: Public, QueryKeys: []string{"node", "limit", "page_token"}}}, Condition: "When --comment is given."},
		},
		Right: RightNone,
	}
}
