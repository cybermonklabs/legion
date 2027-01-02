package tools

import "encoding/json"

func dispatchArchitectureSource() Declaration {
	return Declaration{
		Tool: "dispatch_architecture_source",
		Commands: []Command{
			{
				Path:     []string{"architecture", "source", "list"},
				Fixed:    map[string]json.RawMessage{"action": json.RawMessage("\"list\"")},
				Examples: []string{"dispatch architecture source list --project INFRA"},
			},
		},
		Steps: []Step{
			{
				Name: "list-architecture-source", Role: Main,
				Route: Route{Method: "GET", Path: "/api/v2/projects/{key}/architecture-sources", Document: Public, QueryKeys: []string{"limit", "offset"}},
				Final: []Route{{Method: "GET", Path: "/api/v2/projects/{key}", Document: Public, QueryKeys: []string{"include"}}},
			},
		},
		Right: RightNone,
	}
}
