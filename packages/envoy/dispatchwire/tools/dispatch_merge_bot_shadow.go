package tools

func dispatchMergeBotShadow() Declaration {
	return Declaration{
		Tool:     "dispatch_merge_bot_shadow",
		Commands: []Command{{Path: []string{"merge-bot", "shadow", "view"}, Examples: []string{"dispatch merge-bot shadow view --repo acme/widgets --day 2026-12-07"}}},
		Steps: []Step{{
			Name: "read-shadow", Role: Main,
			Route: Route{Method: "GET", Path: "/api/internal/merge-bot/shadow", Document: Internal, QueryKeys: []string{"repo", "day"}},
			Final: []Route{{Method: "GET", Path: "/api/internal/merges", Document: Internal, QueryKeys: []string{"repo", "day"}}},
		}},
		Right: RightNone,
	}
}
