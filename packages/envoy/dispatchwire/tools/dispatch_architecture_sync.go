package tools

func dispatchArchitectureSync() Declaration {
	return Declaration{
		Tool: "dispatch_architecture_sync",
		Commands: []Command{
			{
				Path:     []string{"architecture", "sync"},
				Examples: []string{"dispatch architecture sync --project INFRA --repo cybermonklabs/legion"},
			},
		},
		Steps: []Step{
			{
				Name: "sync-architecture-source", Role: Main, Writes: true,
				Route: Route{Method: "POST", Path: "/api/v2/projects/{key}/architecture-syncs", Document: Public, BodyMembers: []string{"repos"}},
				Final: []Route{{Method: "PUT", Path: "/api/v2/projects/{key}/sources/{owner}/{repo}", Document: Public, BodyMembers: []string{"sync"}}},
			},
		},
		Right: RightNone,
	}
}
