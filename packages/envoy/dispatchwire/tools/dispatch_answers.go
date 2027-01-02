package tools

func dispatchAnswers() Declaration {
	return Declaration{
		Tool:     "dispatch_answers",
		Commands: []Command{{Path: []string{"answer", "list"}, Examples: []string{"dispatch answer list"}}},
		Steps: []Step{{
			Name: "list-session-answer", Role: Main,
			Route:     Route{Method: "GET", Path: "/api/v2/agents/{session_id}/answers", Document: Public, QueryKeys: []string{"command_outcomes", "as_of", "limit", "offset"}},
			Condition: "Once for each page of answers addressed to the session.",
		}},
		Right: RightNone,
	}
}
