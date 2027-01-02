package tools

func dispatchHandoffRead() Declaration {
	return Declaration{
		Tool:     "dispatch_handoff_read",
		Commands: []Command{{Path: []string{"read"}, Operands: []Operand{{Name: "REF", Binding: "issue", Required: true}}, Targets: []string{"REF=KEY/handoff/PHASE[@vN]"}, Examples: []string{"dispatch read INFRA-3469/handoff/plan@v2"}}},
		Steps: []Step{
			{Name: "resolve-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}}, Condition: "When the handoff's issue is named by an external reference."},
			{Name: "list-issue-handoff", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/issues/{key}/handoffs", Document: Public, QueryKeys: []string{"phase", "include", "sort", "limit", "offset"}}, Final: []Route{{Method: "GET", Path: "/api/v2/handoffs", Document: Public, QueryKeys: []string{"issue", "phase", "include", "sort", "limit", "page_token"}}}, Condition: "When a version is named, once per page of handoff summaries. Otherwise, request the latest handoff for the phase with its body."},
			{Name: "read-handoff", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/handoffs/{id}", Document: Public}, Final: []Route{{Method: "GET", Path: "/api/v2/handoffs", Document: Public, QueryKeys: []string{"ids", "include"}}}, Condition: "When the reference names a version and the list contains it.", BuiltFrom: "list-issue-handoff"},
		},
		Right: RightNone,
	}
}
