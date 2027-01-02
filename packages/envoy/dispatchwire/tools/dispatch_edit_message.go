package tools

func dispatchEditMessage() Declaration {
	return Declaration{
		Tool: "dispatch_edit_message",
		Steps: []Step{
			{
				Name:      "list-issue-message",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}/messages", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/comments", Document: Public, QueryKeys: []string{"issue", "limit", "page_token"}}},
				Condition: "when a short ID occurs in a message reference on an issue",
			},
			{
				Name:      "read-message",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/messages/{id}", Document: Public, QueryKeys: []string{"session"}},
				Final:     []Route{{Method: "GET", Path: "/api/v2/comments/{id}", Document: Public, QueryKeys: []string{"session"}}},
				Condition: "when the ID is a reference and the message\u2019s issue must be checked",
			},
			{
				Name:      "read-issue",
				Role:      Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues/{key}", Document: Public, QueryKeys: []string{"exclude"}},
				Condition: "when the referenced message was missing and the issue must be checked for the refusal",
			},
			{
				Name:   "update-message",
				Role:   Main,
				Route:  Route{Method: "PATCH", Path: "/api/v2/messages/{id}", Document: Public, BodyMembers: []string{"actor", "body"}},
				Final:  []Route{{Method: "PATCH", Path: "/api/v2/comments/{id}", Document: Public, BodyMembers: []string{"actor", "body"}}},
				Writes: true,
			},
		},
		Guards: []Guard{
			{Step: "update-message", Description: "Refuse a message reference that names a different owner from the stored item.", Notice: "the caller's key skipped the client check that the message reference names the stored item's owner; the server does not repeat it"},
		},
		Right: RightNone,
	}
}
