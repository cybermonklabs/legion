package tools

func dispatchSendToAgent() Declaration {
	return Declaration{
		Tool: "dispatch_send_to_agent",
		Commands: []Command{
			{Path: []string{"comment", "create"}, Targets: []string{"--session", "--delivery"}, Examples: []string{"dispatch comment create --session build-agent-27 --delivery aside --body 'The replica check finished.'"}},
			{Path: []string{"comment", "reply"}, Operands: []Operand{{Name: "ID", Binding: "in_reply_to", Required: true}}, Targets: []string{"--delivery"}, Examples: []string{"dispatch comment reply cf893806-5b3c-4e3a-98d2-2c78443dd280 --delivery btw --body 'The report includes all replicas.'"}},
		},
		Steps: []Step{
			{
				Name:      "read-comment",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/comments/{id}", Document: Public, QueryKeys: []string{"session"}},
				Condition: "for comment reply ID --delivery D, once, to refuse a post that is not to an agent or to read its direct session",
			},
			{
				Name:      "create-agent-comment",
				Role:      Main,
				Route:     Route{Method: "POST", Path: "/api/v2/agents/{session_id}/comments", Document: Public, BodyMembers: []string{"body", "delivery", "reply_to", "reply_to_block", "mentions"}},
				Writes:    true,
				Condition: "for comment create --session ID --delivery D and comment reply ID --delivery D; INFRA-9373 release 1 adds this route, and until each production replica serves it the route check refuses the call before it sends (ruling 111c)",
			},
			{
				Name:      "create-agent-message",
				Role:      Main,
				Route:     Route{Method: "POST", Path: "/api/v2/agents/{session_id}/messages", Document: Public, BodyMembers: []string{"body", "delivery", "in_reply_to"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/comments", Document: Public, BodyMembers: []string{"body", "delivery", "reply_to", "agent"}}},
				Writes:    true,
				Condition: "for the old form send-to-agent, served as today until INFRA-3469-dispatch-message-refusal merges (decision 108 (3))",
			},
		},
		Right: RightPerson,
	}
}
