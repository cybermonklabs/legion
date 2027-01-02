package tools

func dispatchRequestApproval() Declaration {
	return Declaration{
		Tool: "dispatch_request_approval",
		Commands: []Command{
			{
				Path:     []string{"approval-request", "create"},
				Examples: []string{"dispatch approval-request create --issue INFRA-3469 --summary 'Approve the rollout plan and its verification criteria.'"},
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
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"include"}},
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
				Condition: "when lookup finds a removed document and the command requires a live one",
			},
			{
				Name: "read-artifact-blocks", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"include"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"include"}}},
				Condition: "when the document has a settled version and lacks a current approval",
			},
			{
				Name: "list-issue-ask", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/asks", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"issue", "limit", "page_token"}}},
				Condition: "when the issue document has ask blocks to check",
			},
			{
				Name: "list-artifact-ask", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}/asks", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/asks", Document: Public, QueryKeys: []string{"document", "limit", "page_token"}}},
				Condition: "when the project document has ask blocks to check",
			},
			{
				Name: "read-artifact-version", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"version", "include"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"version"}}},
				Condition: "when the document has ask blocks to check",
			},
			{
				Name: "read-artifact-text", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"include"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"include"}}},
				Condition: "when ask-block state needs confirmation from the live document",
			},
			{
				Name: "create-approval-request", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/artifacts/{id}/approval-requests", Document: Public, BodyMembers: []string{"actor", "summary", "include_verification"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/asks", Document: Public, BodyMembers: []string{"actor", "summary", "include_verification", "document", "kind"}}},
				BuiltFrom: "read-issue",
			},
		},
		Guards: []Guard{
			{Step: "create-approval-request", Description: "Refuse an approval request while an ask block is open or the latest settled version does not yet contain the block.", Notice: "the caller's key skipped the client check that the document holds no open or unsettled ask block; the server does not repeat it"},
		},
		Right: RightNone,
	}
}
