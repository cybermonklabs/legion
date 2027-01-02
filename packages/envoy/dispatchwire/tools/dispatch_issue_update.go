package tools

func dispatchIssueUpdate() Declaration {
	return Declaration{
		Tool:     "dispatch_issue_update",
		Commands: []Command{{Path: []string{"issue", "update"}, Operands: []Operand{{Name: "KEY", Binding: "issue", Required: true}}, Examples: []string{"dispatch issue update INFRA-3469 --title 'Declare Dispatch routes'"}}},
		Policy:   []string{"priority", "status", "labels", "parent", "folded_into"},
		Steps: []Step{
			{Name: "resolve-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}}, Condition: "When the issue is named by an external reference."},
			{Writes: true, Keyless: true, Name: "close-issue", Role: Main, Route: Route{Method: "POST", Path: "/api/v2/issues/{key}/close", Document: Public, BodyMembers: []string{"request_id", "expected_revision", "reason"}}, Final: []Route{{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"status", "request_id", "expected_sequence", "reason"}}}, Condition: "When --ended is given with --status done, --reason and --expected-sequence."},
			{Name: "read-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"include", "exclude"}}, Condition: "For an ordinary update, or for --dry-run when label validation needs the issue's repository."},
			{Name: "list-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"project", "limit", "offset"}}, Condition: "When --include-children is given, once per page.", BuiltFrom: "read-issue"},
			{Writes: true, Name: "check-issue-status", Role: Support, Route: Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"status", "expected_sequence", "actor", "include_children", "unlink_children", "external_links", "repo", "parent", "dry_run"}}, Condition: "Before posting a reason for a status change when --reason is given without --folded-into.", BuiltFrom: "read-issue"},
			{Name: "create-comment", Role: Support, Route: Route{Method: "POST", Path: "/api/v2/issues/{key}/comments", Document: Public, BodyMembers: []string{"body", "actor"}}, Final: []Route{{Method: "POST", Path: "/api/v2/comments", Document: Public, BodyMembers: []string{"issue", "body", "actor"}}}, Writes: true, Condition: "For a successful status dry run with --reason and without --folded-into."},
			{Name: "update-issue", Role: Main, Route: Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"status", "folded_into", "fold_reason", "title", "labels", "labels_add", "priority", "assignee", "route", "external_links", "repo", "parent", "advances", "advances_revision", "components", "due_date", "rank", "expected_sequence", "actor", "include_children", "unlink_children"}}, Writes: true, Condition: "For an ordinary update, after the status dry run and reason comment if required.", BuiltFrom: "read-issue"},
		},
		Guards: []Guard{{Step: "update-issue", Description: "Refuse --status done without --folded-into when the issue read before the write is already closed.", ServerTwin: "issueStateRun.plan in packages/envoy/internal/dispatch/api/issues/issue_state_v2.go (409 ISSUE_CLOSED)"}},
		Right:  RightNone,
	}
}
