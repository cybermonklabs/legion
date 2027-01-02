package tools

func dispatchResult() Declaration {
	return Declaration{
		Tool: "dispatch_result",
		Commands: []Command{
			{
				Path: []string{"result", "record"},
				Examples: []string{
					"dispatch result record --issue DSP-42 --check k1 --verdict fail --commit 1111111111111111111111111111111111111111 --observed 'The check failed'",
					"dispatch result record --project DSP --check ci/one --verdict pass --commit 1111111111111111111111111111111111111111",
				},
			},
			{
				Path:     []string{"result", "retract"},
				Operands: []Operand{{Name: "ID", Binding: "retract", Required: true}},
				Examples: []string{"dispatch result retract 01942af2-2000-7000-8000-000000000042 --reason 'The run checked the wrong commit'"},
			},
		},
		Steps: []Step{
			{
				Name: "create-project-result", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/projects/{key}/spec-check-results", Document: Public, BodyMembers: []string{"commit", "check", "verdict", "observed"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/results", Document: Public, BodyMembers: []string{"project", "commit", "check", "verdict", "observed"}}},
				Condition: "When --project is given outside a dry run.",
			},
			{
				Name: "set-result-state", Role: Main, Writes: true,
				Route:     Route{Method: "PUT", Path: "/api/v2/results/{id}/state", Document: Public, BodyMembers: []string{"actor", "reason", "state"}},
				Final:     []Route{{Method: "PATCH", Path: "/api/v2/results/{id}", Document: Public, BodyMembers: []string{"actor", "reason", "state"}}},
				Condition: "When result retract runs outside a dry run, set the state to retracted.",
			},
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "When --issue names an external reference.",
			},
			{
				Writes: true,
				Name:   "preview-result-carry", Role: Main, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/result-carries/dry-run", Document: Public, BodyMembers: []string{"actor", "check", "commit", "screenshots", "carried_from", "reason"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/results", Document: Public, BodyMembers: []string{"issue", "actor", "check", "commit", "screenshots", "carried_from", "reason", "dry_run"}}},
				Condition: "When --issue and --carried-from are given in a dry run.",
			},
			{
				Writes: true,
				Name:   "preview-result", Role: Main, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/results/dry-run", Document: Public, BodyMembers: []string{"actor", "check", "commit", "screenshots", "verdict", "surface", "run", "observed", "negative_control", "failed", "skipped", "excluded", "request_id", "ran"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/results", Document: Public, BodyMembers: []string{"issue", "actor", "check", "commit", "screenshots", "verdict", "surface", "run", "observed", "negative_control", "failed", "skipped", "excluded", "request_id", "ran", "dry_run"}}},
				Condition: "When --issue is given without --carried-from in a dry run.",
			},
			{
				Name: "create-result-carry", Role: Main, Writes: true, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/result-carries", Document: Public, BodyMembers: []string{"actor", "check", "commit", "screenshots", "carried_from", "reason"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/results", Document: Public, BodyMembers: []string{"issue", "actor", "check", "commit", "screenshots", "carried_from", "reason"}}},
				Condition: "When --issue and --carried-from are given outside a dry run.",
			},
			{
				Name: "create-result", Role: Main, Writes: true, BuiltFrom: "resolve-issue",
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/results", Document: Public, BodyMembers: []string{"actor", "check", "commit", "screenshots", "verdict", "surface", "run", "observed", "negative_control", "failed", "skipped", "excluded", "request_id", "ran"}},
				Final:     []Route{{Method: "POST", Path: "/api/v2/results", Document: Public, BodyMembers: []string{"issue", "actor", "check", "commit", "screenshots", "verdict", "surface", "run", "observed", "negative_control", "failed", "skipped", "excluded", "request_id", "ran"}}},
				Condition: "When --issue is given without --carried-from outside a dry run.",
			},
		},
		Right: RightNone,
	}
}
