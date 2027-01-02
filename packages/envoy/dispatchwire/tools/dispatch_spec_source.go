package tools

func dispatchSpecSource() Declaration {
	return Declaration{
		Tool: "dispatch_spec_source",
		Steps: []Step{
			{
				Name: "list-spec-source", Role: Main,
				Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/spec-sources", Document: Public},
				Final: []Route{{Method: "GET", Path: "/api/v2/projects/{key}", Document: Public, QueryKeys: []string{"include"}}},
			},
		},
		Right: RightNone,
	}
}
