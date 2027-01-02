package tools

func dispatchArtifact() Declaration {
	return Declaration{
		Tool: "dispatch_artifact",
		Commands: []Command{{
			Path:     []string{"artifact", "upload"},
			Examples: []string{"dispatch artifact upload --issue INFRA-3469 --name notes.md --path notes.md"},
		}},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name: "round-trip-markdown", Role: Support, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/markdown-round-trips", Document: Public, BodyMembers: []string{"markdown", "new_document"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"dry_run"}, BodyMembers: []string{"content", "new_document"}}},
				Condition: "when nonempty Markdown is supplied as inline content",
			},
			{
				Name: "round-trip-file", Role: Support, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/markdown-file-round-trips", Document: Public, BodyMembers: []string{"file", "new_document"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"dry_run"}, BodyMembers: []string{"file", "new_document"}}},
				Condition: "when the command reads the upload as a Markdown file",
			},
			{
				Name: "read-limit-set", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/limit-set", Document: Public},
				Final:     []Route{{Method: "GET", Path: "/api/v2/schema", Document: Public}},
				Condition: "when a regular file that the command did not read as Markdown exceeds the local size threshold",
			},
			{
				Name: "list-issue-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/artifacts", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"issue", "limit", "page_token"}}},
				Condition: "for an issue upload with a file or nonblank content, unless forced with a supplied delete count or forced for a file or picture",
			},
			{
				Name: "list-project-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/projects/{key}/artifacts", Document: Public, QueryKeys: []string{"issue", "reference", "limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents", Document: Public, QueryKeys: []string{"project", "issue", "reference", "limit"}}},
				Condition: "for a project upload with a file or nonblank content, unless forced with a supplied delete count or forced for a file or picture",
			},
			{
				Name: "read-artifact", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"version"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"version"}}},
				Condition: "when the name lookup finds a match without version counts and the upload lacks --force",
			},
			{
				Name: "read-artifact-text", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/artifacts/{id}", Document: Public, QueryKeys: []string{"include"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/documents/{id}", Document: Public, QueryKeys: []string{"include"}}},
				Condition: "when replacing an existing document and no delete count was supplied",
			},
			{
				Name: "upload-issue-artifact", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/artifacts", Document: Public, BodyMembers: []string{"name", "summary", "precondition", "actor", "delete_count", "content", "file"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/documents", Document: Public, BodyMembers: []string{"name", "summary", "precondition", "actor", "delete_count", "content", "file", "issue"}}},
				Condition: "when the upload belongs to an issue",
				BuiltFrom: "read-artifact-text",
			},
			{
				Name: "upload-project-artifact", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/projects/{key}/artifacts", Document: Public, BodyMembers: []string{"name", "summary", "precondition", "actor", "delete_count", "content", "file"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/documents", Document: Public, BodyMembers: []string{"name", "summary", "precondition", "actor", "delete_count", "content", "file", "project"}}},
				Condition: "when the upload belongs to a project",
				BuiltFrom: "read-artifact-text",
			},
		},
		Guards: []Guard{
			{Step: "upload-issue-artifact", Description: "Refuse a file or picture larger than the server's file limit.", ServerTwin: "UploadKind (api/documents/artifacts.go)"},
			{Step: "upload-project-artifact", Description: "Refuse a file or picture larger than the server's file limit.", ServerTwin: "UploadKind (api/documents/artifacts.go)"},
			{Step: "upload-issue-artifact", Description: "Refuse the upload if its name already exists and --force is absent.", Notice: "the caller's key skipped the client check that the upload name is unused without --force; the server does not repeat it"},
			{Step: "upload-project-artifact", Description: "Refuse the upload if its name already exists and --force is absent.", Notice: "the caller's key skipped the client check that the upload name is unused without --force; the server does not repeat it"},
		},
		Right: RightNone,
	}
}
