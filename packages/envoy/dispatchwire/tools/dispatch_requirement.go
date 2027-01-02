package tools

import "encoding/json"

func dispatchRequirement() Declaration {
	return Declaration{
		Tool: "dispatch_requirement",
		Commands: []Command{
			{
				Path:     []string{"statement", "create"},
				Examples: []string{"dispatch statement create --issue INFRA-3469 --under dispatch://INFRA-3469/ask/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --text 'The queue keeps each message for 72 hours.'"},
			},
			{
				Path:     []string{"statement", "update"},
				Operands: []Operand{{Name: "NODE", Binding: "node", Required: true}},
				Examples: []string{"dispatch statement update dispatch://requirement/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --issue INFRA-3469 --text 'The queue keeps each message for 72 hours.'"},
			},
			{
				Path:     []string{"statement", "delete"},
				Operands: []Operand{{Name: "NODE", Binding: "node", Required: true}},
				Fixed:    map[string]json.RawMessage{"delete": json.RawMessage("true")},
				Examples: []string{"dispatch statement delete dispatch://requirement/f2e8b70e-c7da-4f0a-9ebc-ec88aaa47e62 --issue INFRA-3469"},
			},
		},
		Policy: []string{"delete"},
		Steps: []Step{
			{
				Name: "resolve-issue", Role: Support,
				Route:     Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}},
				Condition: "when the issue is given as an external repository reference",
			},
			{
				Name: "apply-node-operation", Role: Main, Writes: true,
				Route:     Route{Method: "POST", Path: "/api/v2/issues/{key}/node-operations", Document: Public, BodyMembers: []string{"actor", "ops"}},
				Final:     []Route{{Method: "PATCH", Path: "/api/v2/nodes", Document: Public, BodyMembers: []string{"actor", "ops", "issue"}}},
				BuiltFrom: "resolve-issue",
			},
		},
		Right: RightNone,
	}
}
