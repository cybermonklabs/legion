package tools

func dispatchApi() Declaration {
	return Declaration{
		Tool:     "dispatch_api",
		Commands: []Command{{Path: []string{"api"}, Examples: []string{"dispatch api --path /api/v2/issues/INFRA-3469/events"}}},
		Going:    Going{Excluded: "dispatch_api sends a request of any route of the table under /api/v1 and /api/v2, the writes the catalogue leaves out among them"},
		Raw:      true,
		Right:    RightNone,
	}
}
