package tools

import "encoding/json"

func dispatchClaim() Declaration {
	return Declaration{
		Tool: "dispatch_claim",
		Commands: []Command{
			{Path: []string{"issue", "claim"}, Operands: []Operand{{Name: "KEY", Binding: "issue", Required: true}}, Examples: []string{"dispatch issue claim INFRA-3469"}},
			{Path: []string{"issue", "release"}, Operands: []Operand{{Name: "KEY", Binding: "issue", Required: true}}, Fixed: map[string]json.RawMessage{"release": json.RawMessage("true")}, Examples: []string{"dispatch issue release INFRA-3469"}},
		},
		Steps: []Step{
			{Name: "resolve-issue", Role: Support, Route: Route{Method: "GET", Path: "/api/v2/issues", Document: Public, QueryKeys: []string{"ref"}}, Condition: "When the issue is named by an external reference."},
			{Name: "set-claim", Role: Main, Route: Route{Method: "PUT", Path: "/api/v2/issues/{key}/claim", Document: Public, BodyMembers: []string{"actor"}}, Final: []Route{{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"claim", "actor"}}}, Writes: true, Condition: "When the command is issue claim."},
			{Name: "delete-claim", Role: Main, Route: Route{Method: "DELETE", Path: "/api/v2/issues/{key}/claim", Document: Public, BodyMembers: []string{"actor"}}, Final: []Route{{Method: "PATCH", Path: "/api/v2/issues/{key}", Document: Public, BodyMembers: []string{"claim", "actor"}}}, Writes: true, Condition: "When the command is issue release."},
		},
		Right: RightNone,
	}
}
