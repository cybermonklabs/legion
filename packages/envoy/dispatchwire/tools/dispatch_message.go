package tools

func dispatchMessage() Declaration {
	return Declaration{
		Tool: "dispatch_message",
		Steps: []Step{
			{
				Name:      "list-issue-by-reference",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name:      "read-message",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/messages/{id}", Document: Public, QueryKeys: []string{"session"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/comments/{id}", Document: Public, QueryKeys: []string{"session"}}},
				Condition: "when a direct reply needs the delivery attempt that reached this session",
			},
			{
				Name:      "upload-agent-image",
				Role:      Support,
				Route:     Route{Method: "POST", Path: "/api/v2/agents/{session_id}/artifacts", Document: Public, BodyMembers: []string{"name", "file", "actor"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/documents", Document: Public, BodyMembers: []string{"name", "file", "actor", "agent"}}},
				Writes:    true,
				Condition: "once for each --image when replying in the receiving session\u2019s direct conversation",
			},
			{
				Name:      "reply-message",
				Role:      Main,
				Route:     Route{Method: "POST", Path: "/api/v2/messages/{id}/replies", Document: Public, QueryKeys: []string{"follow_up"}, BodyMembers: []string{"body", "attempt", "actor"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/comments", Document: Public, BodyMembers: []string{"body", "reply_to", "actor"}}, {Method: "PATCH", Path: "/api/v2/deliveries/{id}", Document: Public, BodyMembers: []string{"attempt", "state"}}},
				Writes:    true,
				Condition: "when replying by ID without an issue",
				BuiltFrom: "read-message",
			},
			{
				Name:      "upload-issue-image",
				Role:      Support,
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/artifacts", Document: Public, BodyMembers: []string{"name", "file", "actor"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/documents", Document: Public, BodyMembers: []string{"name", "file", "actor", "issue"}}},
				Writes:    true,
				Condition: "once for each --image when posting or replying on an issue",
				BuiltFrom: "list-issue-by-reference",
			},
			{
				Name:      "create-issue-message",
				Role:      Main,
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/messages", Document: Public, BodyMembers: []string{"body", "in_reply_to", "in_reply_to_block", "actor"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/comments", Document: Public, BodyMembers: []string{"body", "reply_to", "reply_to_block", "actor", "issue"}}},
				Writes:    true,
				Condition: "when posting or replying on an issue",
				BuiltFrom: "list-issue-by-reference",
			},
			{
				Name:      "read-issue",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}},
				Condition: "when cadence advice omits whether the issue is managed by Legion; also reads each parent until the answer is known",
			},
		},
		Right: RightNone,
	}
}
