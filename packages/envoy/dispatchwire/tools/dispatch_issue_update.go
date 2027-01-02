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
			{Name: "update-issue", Role: Main, Route: Route{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"status", "folded_into", "fold_reason", "title", "labels", "labels_add", "priority", "assignee", "route", "external_links", "repo", "parent", "advances", "advances_revision", "components", "due_date", "rank", "expected_sequence", "actor", "include_children", "unlink_children"}}, Writes: true, Condition: "For an ordinary update of fields other than the state, before set-state.", BuiltFrom: "read-issue"},
			{Writes: true, Name: "set-state", Role: Main, Route: Route{Method: "PUT", Path: "/api/v2/issues/{key}/state", Document: Public, BodyMembers: []string{"actor", "dry_run", "expected_sequence", "include_children", "include_parent", "reason", "state", "unlink_children"}}, Final: []Route{{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"status", "reason", "expected_sequence", "actor"}}}, Condition: "When --status is given: the state and its reason in one write, sent last, after the update-issue write of any other field.", BuiltFrom: "read-issue"},
		},
		Guards: []Guard{{Step: "set-state", Description: "Refuse --status done without --folded-into when the issue read before the write is already closed.", ServerTwin: "issueStateRun.plan in packages/envoy/internal/dispatch/api/issues/issue_state_v2.go (409 ISSUE_CLOSED)"}},
		Right:  RightNone,
	}
}
