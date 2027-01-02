package tools

func dispatchMergeBotStaging() Declaration {
	return Declaration{
		Tool:     "dispatch_merge_bot_staging",
		Commands: []Command{{Path: []string{"merge-bot", "staging", "list"}, Examples: []string{"dispatch merge-bot staging list --repo acme/widgets --day 2026-12-07"}}},
		Steps: []Step{{
			Name: "list-staging", Role: Main,
			Route: Route{Method: "GET", Path: "/api/v2/merge-bot/staging", Document: Public, QueryKeys: []string{"repo", "day"}},
			Final: []Route{{Method: "GET", Path: "/api/internal/merges", Document: Internal, QueryKeys: []string{"repo", "day"}}},
		}},
		Right: RightNone,
	}
}
