package tools

func dispatchSearch() Declaration {
	return Declaration{
		Tool:     "dispatch_search",
		Commands: []Command{{Path: []string{"search"}, Operands: []Operand{{Name: "WORDS", Binding: "query"}}, Examples: []string{"dispatch search declaration routes", "dispatch search --query 'declaration routes'"}}},
		Steps: []Step{
			{Name: "search-result", Role: Main, Route: Route{Method: "GET", Path: "/api/v2/search-results", Document: Public, QueryKeys: []string{"q", "project", "limit", "offset", "kind"}}, Final: []Route{{Method: "GET", Path: "/api/v2/search", Document: Public, QueryKeys: []string{"q", "project", "limit", "page_token", "kind"}}}, Condition: "When --as-of is absent."},
			{Name: "search-result-at-cut", Role: Main, Route: Route{Method: "GET", Path: "/api/v1/search/results", Document: Unlisted, QueryKeys: []string{"q", "project", "limit", "offset", "kind", "as_of"}}, Condition: "When --as-of is given."},
		},
		Right: RightNone,
	}
}
